package cli

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/ai"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
)

func configPath(path string) (string, error) {
	if path != "" {
		return path, nil
	}
	return config.DefaultPath()
}
func loadConfig(path string) (config.Config, error) {
	p, e := configPath(path)
	if e != nil {
		return config.Config{}, e
	}
	c, e := config.Load(p)
	if path == "" && errors.Is(e, os.ErrNotExist) {
		return config.Config{}, nil
	}
	return c, e
}
func routing(a arguments) (config.Config, config.Route, error) {
	providerKind, e := config.ParseProviderKind(a.provider)
	if e != nil {
		return config.Config{}, config.Route{}, e
	}
	c, e := loadConfig(a.config)
	if e != nil {
		return c, config.Route{}, e
	}
	if c.Version == 0 {
		if a.model == "" {
			return c, config.Route{}, errors.New("configure a provider or supply --base-url and --model")
		}
		profile := config.Profile{BaseURL: a.baseURL, Model: a.model, ContextLength: config.DefaultContextLength}
		if preset := providerPresetProfile(providerKind); preset != nil {
			profile = *preset
			profile.Model = a.model
			if a.baseURL != "" {
				profile.BaseURL = a.baseURL
			}
		}
		if profile.BaseURL == "" {
			return c, config.Route{}, errors.New("configure a provider URL or supply --base-url")
		}
		c = config.Config{
			Version: 1, Routing: config.Routing{Primary: requestProfile},
			Profiles: map[string]config.Profile{requestProfile: profile},
		}
	}
	r, e := config.ResolveRouting(c, config.Overrides{
		Provider:              providerKind,
		ProviderDefaults:      providerPresetProfile(providerKind),
		Primary:               a.profile,
		Fallback:              a.fallback,
		NoFallback:            a.noFallback,
		BaseURL:               a.baseURL,
		Model:                 a.model,
		APIKey:                a.apiKey,
		APIKeyEnv:             a.apiKeyEnv,
		APIKeyFile:            a.apiKeyFile,
		ContextLength:         a.contextLength,
		MaximumOutputTokens:   a.maxOutput,
		RequestTimeoutSeconds: a.requestTimeoutSeconds,
	})
	return c, r, e
}

func providerPresetProfile(provider config.ProviderKind) *config.Profile {
	for _, preset := range ai.Presets() {
		if preset.Provider == provider {
			return &preset.Profile
		}
	}
	return nil
}

func loadPrompt(a arguments, read func(string) (json.RawMessage, error)) (string, error) {
	if a.systemPrompt != "" && a.promptFile != "" {
		return "", errors.New("use one system prompt override")
	}
	if a.promptFile != "" {
		b, e := read(a.promptFile)
		return string(b), e
	}
	return a.systemPrompt, nil
}

func applyRunCredential(a arguments, cfg config.Config, route *config.Route) error {
	if a.apiKey == "" && a.apiKeyEnv == "" && a.apiKeyFile == "" {
		return nil
	}
	count := 0
	for _, s := range []string{a.apiKey, a.apiKeyEnv, a.apiKeyFile} {
		if s != "" {
			count++
		}
	}
	if count != 1 {
		return errors.New("use one credential override")
	}
	token := a.apiKey
	if token == "" {
		ref := config.SecretSource{Kind: "env", Name: a.apiKeyEnv}
		if a.apiKeyFile != "" {
			ref = config.SecretSource{Kind: "file", Name: a.apiKeyFile}
		}
		value, err := config.ResolveToken(config.ProviderSnapshot{Auth: ref}, cfg, nil)
		if err != nil {
			return err
		}
		token = value
	}
	route.RuntimeSecrets = map[string]string{route.Primary.Name: token}
	return nil
}

const (
	requestProfile = "request"
)
