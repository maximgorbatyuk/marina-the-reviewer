package staticanalysis

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type jsxRuntime uint8

const (
	jsxUnknown jsxRuntime = iota
	jsxAutomatic
	jsxClassic
	jsxConflicting
)

var webConfigNames = []string{
	"tsconfig.json", "tsconfig.test.json", "tsconfig.spec.json", "package.json",
	".babelrc", ".babelrc.json", ".babelrc.js", ".babelrc.cjs", ".babelrc.mjs",
	"babel.config.json", "babel.config.js", "babel.config.cjs", "babel.config.mjs", "babel.config.ts",
	"craco.config.js", "craco.config.cjs", "craco.config.ts",
	"jest.config.js", "jest.config.cjs", "jest.config.mjs", "jest.config.ts", "jest.config.json",
}

type webProject struct {
	configs    map[string]json.RawMessage
	tsConfigs  map[string]webTSConfig
	unverified bool
}

type webTSConfig struct {
	Options struct {
		JSX             string              `json:"jsx"`
		JSXFactory      string              `json:"jsxFactory"`
		JSXFragment     string              `json:"jsxFragmentFactory"`
		Target          string              `json:"target"`
		NoLib           bool                `json:"noLib"`
		Lib             []string            `json:"lib"`
		BaseURL         *string             `json:"baseUrl"`
		Paths           map[string][]string `json:"paths"`
		ModuleDetection string              `json:"moduleDetection"`
	} `json:"compilerOptions"`
	Extends    json.RawMessage `json:"extends"`
	References json.RawMessage `json:"references"`
	Files      []string        `json:"files"`
	Include    []string        `json:"include"`
	Exclude    []string        `json:"exclude"`
}

func pinnedWebProjects(ctx context.Context, snapshot review.Snapshot, context *review.StaticContext, policy Policy) [2]webProject {
	projects := [2]webProject{{configs: map[string]json.RawMessage{}}, {configs: map[string]json.RawMessage{}}}
	for i := range projects {
		projects[i].tsConfigs = map[string]webTSConfig{}
	}
	add := func(source *review.SourceSnapshot, name string, revision review.Revision, unavailable bool) {
		if ctx.Err() != nil || !slices.Contains(webConfigNames, path.Base(name)) {
			return
		}
		var raw json.RawMessage
		if !unavailable && source != nil && policy.sourceExclusion(name, source) == "" && len(source.Content) <= 256<<10 {
			normalized := source.Content
			if strings.HasPrefix(path.Base(name), "tsconfig") {
				normalized = webJSONC(normalized)
			}
			switch path.Base(name) {
			case "babel.config.js", "babel.config.cjs", "babel.config.mjs", ".babelrc.js", ".babelrc.cjs", ".babelrc.mjs",
				"craco.config.js", "craco.config.cjs":
				raw = webLiteralConfig(ctx, normalized)
			default:
				if webUniqueJSONObject(normalized) {
					raw = json.RawMessage(normalized)
				}
			}
		}
		projects[revision].configs[name] = raw
		if path.Base(name) == "tsconfig.json" {
			var config webTSConfig
			if json.Unmarshal(raw, &config) == nil {
				projects[revision].tsConfigs[name] = config
			}
		}
	}
	if context != nil {
		for i := range context.Sources {
			source := &context.Sources[i]
			add(source, source.Path, source.Revision, false)
		}
		for _, gap := range context.Missing {
			if gap.Path == "" {
				projects[gap.Revision].unverified = true
			}
			add(nil, gap.Path, gap.Revision, true)
		}
	}
	for i := range snapshot.Files {
		file := &snapshot.Files[i]
		if file.Operation != "A" {
			add(file.Base, file.OldPath, review.Base, file.BaseIsSymlink || file.IsBinary)
		}
		if file.Operation != "D" {
			add(file.Head, file.NewPath, review.Head, file.HeadIsSymlink || file.IsBinary)
		}
	}
	return projects
}

func (project webProject) tsConfig(name string) (string, webTSConfig, bool) {
	var config webTSConfig
	if project.unverified {
		return "", config, false
	}
	for dir := path.Dir(name); ; dir = path.Dir(dir) {
		filename := path.Join(dir, "tsconfig.json")
		if _, exists := project.configs[filename]; exists {
			config, ok := project.tsConfigs[filename]
			if !ok || config.Extends != nil || config.References != nil ||
				!config.includes(dir, name) {
				return dir, config, false
			}
			return dir, config, true
		}
		if dir == "." || dir == "/" {
			return ".", config, true
		}
	}
}

func (config webTSConfig) includes(dir, name string) bool {
	relative := strings.TrimPrefix(name, strings.TrimSuffix(dir, "/")+"/")
	for _, pattern := range config.Exclude {
		if strings.ContainsAny(pattern, "*?") || webPathIncludes(pattern, relative) {
			return false
		}
	}
	if config.Files == nil && config.Include == nil {
		return true
	}
	if slices.Contains(config.Files, relative) {
		return true
	}
	for _, pattern := range config.Include {
		if pattern == "**/*" || webPathIncludes(strings.TrimSuffix(pattern, "/**/*"), relative) {
			return true
		}
	}
	return false
}

func webPathIncludes(pattern, name string) bool {
	pattern = strings.TrimPrefix(pattern, "./")
	return name == pattern || strings.HasPrefix(name, strings.TrimSuffix(pattern, "/")+"/")
}

func parseJSXRuntime(runtime string) jsxRuntime {
	switch runtime {
	case "automatic", "react-jsx", "react-jsxdev":
		return jsxAutomatic
	case "classic", "react":
		return jsxClassic
	}
	return jsxUnknown
}

func (project webProject) jsx(name, suffix string) jsxRuntime {
	if project.unverified {
		return jsxUnknown
	}
	test := styleTestPath(name)
	babel := jsxUnknown
	testBabel := false
	for dir := path.Dir(name); ; dir = path.Dir(dir) {
		cracoBuild := false
		for _, candidate := range webConfigNames {
			raw, found := project.configs[path.Join(dir, candidate)]
			if !found {
				continue
			}
			switch candidate {
			case "tsconfig.json":
			case "tsconfig.spec.json", "tsconfig.test.json", "jest.config.js",
				"jest.config.cjs", "jest.config.mjs", "jest.config.ts":
				if test {
					return jsxUnknown
				}
			case "jest.config.json":
				if test {
					if testBabel || !webJestUsesBabel(raw, name) {
						return jsxUnknown
					}
					testBabel = true
				}
			case "package.json":
				var pkg map[string]json.RawMessage
				if json.Unmarshal(raw, &pkg) != nil || pkg["babel"] != nil {
					return jsxUnknown
				}
				if test && pkg["jest"] != nil {
					if testBabel || !webJestUsesBabel(pkg["jest"], name) {
						return jsxUnknown
					}
					testBabel = true
				}
				var scripts map[string]string
				cracoBuild = json.Unmarshal(pkg["scripts"], &scripts) == nil && scripts["build"] == "craco build"
			case "babel.config.json", ".babelrc.json", ".babelrc", "babel.config.js", "babel.config.cjs",
				"babel.config.mjs", ".babelrc.js", ".babelrc.cjs", ".babelrc.mjs":
				runtime := webBabelRuntime(raw)
				if runtime == jsxUnknown || babel != jsxUnknown && babel != runtime {
					return jsxUnknown
				}
				babel = runtime
			case "craco.config.js", "craco.config.cjs":
				runtime := webCracoRuntime(raw)
				if runtime == jsxUnknown || babel != jsxUnknown && babel != runtime {
					return jsxUnknown
				}
				if !test && cracoBuild {
					babel = runtime
				}
			default:
				// Executable configs may override the transform for this file.
				return jsxUnknown
			}
		}
		if dir == "." || dir == "/" {
			break
		}
	}
	if suffix != ".tsx" {
		if test && !testBabel {
			return jsxUnknown
		}
		return babel
	}
	_, config, ok := project.tsConfig(name)
	if !ok || config.Options.JSXFactory != "" || config.Options.JSXFragment != "" {
		return jsxUnknown
	}
	if testBabel && babel == jsxUnknown {
		return jsxUnknown
	}
	runtime := jsxUnknown
	switch strings.ToLower(config.Options.JSX) {
	case "react-jsx", "react-jsxdev":
		runtime = jsxAutomatic
	case "react":
		runtime = jsxClassic
	}
	if babel != jsxUnknown && babel != runtime {
		return jsxUnknown
	}
	return runtime
}

func webCracoRuntime(raw json.RawMessage) jsxRuntime {
	var config, babel map[string]json.RawMessage
	if json.Unmarshal(raw, &config) != nil || json.Unmarshal(config["babel"], &babel) != nil {
		return jsxUnknown
	}
	if len(babel) == 1 && babel["loaderOptions"] != nil {
		return webBabelRuntime(babel["loaderOptions"])
	}
	return webBabelRuntime(config["babel"])
}

func webJestUsesBabel(raw json.RawMessage, name string) bool {
	var config map[string]json.RawMessage
	if json.Unmarshal(raw, &config) != nil || config["projects"] != nil || config["preset"] != nil ||
		config["transformIgnorePatterns"] != nil {
		return false
	}
	var transforms map[string]string
	if json.Unmarshal(config["transform"], &transforms) != nil || len(transforms) != 1 {
		return false
	}
	for pattern, transformer := range transforms {
		if transformer != "babel-jest" {
			return false
		}
		switch pattern {
		case `^.+\.[jt]sx?$`, `^.+\.(js|jsx|ts|tsx)$`:
			return true
		case `^.+\.jsx?$`:
			return strings.HasSuffix(name, ".jsx") || strings.HasSuffix(name, ".js")
		}
	}
	return false
}

func webBabelRuntime(raw json.RawMessage) jsxRuntime {
	var config map[string]json.RawMessage
	if json.Unmarshal(raw, &config) != nil || len(config) != 1 {
		return jsxUnknown
	}
	var presets [][]json.RawMessage
	if json.Unmarshal(config["presets"], &presets) != nil || len(presets) != 1 || len(presets[0]) != 2 {
		return jsxUnknown
	}
	var name string
	var options map[string]json.RawMessage
	if json.Unmarshal(presets[0][0], &name) != nil || name != "@babel/preset-react" ||
		json.Unmarshal(presets[0][1], &options) != nil {
		return jsxUnknown
	}
	if options["pragma"] != nil || options["pragmaFrag"] != nil {
		return jsxUnknown
	}
	var runtime string
	if json.Unmarshal(options["runtime"], &runtime) != nil {
		return jsxUnknown
	}
	switch runtime {
	case "automatic":
		return jsxAutomatic
	case "classic":
		return jsxClassic
	}
	return jsxUnknown
}
