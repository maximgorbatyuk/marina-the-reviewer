package staticanalysis

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticWebConventions(t *testing.T) {
	const baseBody = "function calculate(input) {\n" +
		"  // TODO: previously recorded\n" +
		"  return input;\n" +
		"}\n"
	const headBody = "function calculate(input) {\n" +
		"  // TODO: previously recorded\n" +
		"  const bad_value = input + 17;\n" +
		"  // TODO: explain this adjustment\n" +
		"  // input = input + 17;\n" +
		"  /** @example input = input + 17; */\n" +
		"  // return rows after processing\n" +
		"  return bad_value;\n" +
		"}\n"

	for _, test := range []struct {
		language          Language
		extension, prefix string
	}{
		{JavaScript, ".mjs", "const MAX_COUNT = 17;\nconst display = 'TODO: input = input + 17;';\n"},
		{TypeScript, ".mts", "const MAX_COUNT: number = 17;\nconst display = 'TODO: input = input + 17;';\ntype Choice = 17 | 19;\n"},
	} {
		t.Run(string(test.language), func(t *testing.T) {
			repo := t.TempDir()
			fixtureGit(t, repo, "init", "-q")
			file := "sample" + test.extension
			path := filepath.Join(repo, file)
			writeFixtureSource(t, path, test.prefix+baseBody)
			base := commitFixture(t, repo, "base")
			writeFixtureSource(t, path, test.prefix+headBody)
			head := commitFixture(t, repo, "head")
			writeFixtureSource(t, path, test.prefix+baseBody)
			snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
			if err != nil {
				t.Fatal(err)
			}
			selection, err := Select(t.Context(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			policy := DefaultPolicy()
			for _, id := range RuleIDs() {
				setting := policy.Rule(test.language, id)
				setting.Enabled = false
				policy.Rules[test.language][id] = setting
			}
			first := 5
			if test.language == TypeScript {
				first++
			}
			want := map[RuleID]int{
				"NAMING_CONVENTION":  first,
				"MAGIC_NUMBER":       first,
				"TODO_FIXME":         first + 1,
				"COMMENTED_OUT_CODE": first + 2,
			}
			for id := range want {
				policy.Rules[test.language][id] = RuleSettings{Enabled: true, Severity: Info}
			}
			result, err := selection.Analyze(t.Context(), policy)
			if err != nil {
				t.Fatalf("expected four style rules for %s: %v", test.language, err)
			}
			if len(result.Findings) != len(want) {
				t.Fatalf("unexpected style findings: %+v", result.Findings)
			}
			for _, finding := range result.Findings {
				if want[finding.RuleID] != finding.Range.StartLine || finding.Path != file || finding.Severity != Info {
					t.Errorf("unexpected finding: %+v", finding)
				}
				delete(want, finding.RuleID)
			}
			for _, id := range []RuleID{"NAMING_CONVENTION", "MAGIC_NUMBER", "TODO_FIXME", "COMMENTED_OUT_CODE"} {
				policy.Rules[test.language][id] = RuleSettings{Severity: Info}
			}
			result, err = selection.Analyze(t.Context(), policy)
			if err != nil || len(result.Findings) > 0 {
				t.Fatalf("disabled style rules should be silent: %+v, %v", result.Findings, err)
			}
		})
	}
}

func TestStaticWebStyleEvidence(t *testing.T) {
	const source = `/** @example input = 99; */
import { external_name } from "library";

class LocalBox {
    #bad_name(count) { return count + -17 + 0x2a; }
    "framework-slot"() {}
    get legacy_name() { return "TODO 123"; }
}

class Derived extends LocalBox {
    legacy_hook() { return 19; }
}

function Card() { return <div />; }
const Item = () => <Card />;
const Wrapped = wrap(Item);
const preview = <Wrapped />;
const MAX_COUNT = 6 * 7;
const GROUPS = { lower: [4, 12], upper: 12 };
let pendingItem;
switch (pendingItem) { case (-61): break; }
const reply = "TODO: 103";
const view = <div>TODO: 103 {/* FIXME: actual comment */}{4 + 23}</div>;
const output = ` + "\x60" + `TODO: ${view}${9.25}` + "\x60" + `;
    let some\u005fbound = 29;
`

	for _, test := range []struct {
		suffix string
		parse  func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error)
		prefix string
	}{
		{".jsx", parseJavaScriptMetrics, ""},
		{".tsx", parseTypeScriptMetrics, "interface Contract { required_name(data: 51): 61; }\ntype Choice = -49 | 41;\nclass Pager { readonly pageSize = 25; }\n"},
	} {
		t.Run(test.suffix, func(t *testing.T) {
			content := test.prefix + source
			metrics, err := test.parse(t.Context(), &review.SourceSnapshot{Path: "sample" + test.suffix, Content: content}, test.suffix)
			if err != nil || !metrics.complete || len(metrics.style.reasons) != 0 {
				t.Fatalf("expected complete style evidence: %s %+v %v", metrics.reason, metrics.style.reasons, err)
			}
			names := map[string]styleNameKind{}
			for _, candidate := range metrics.style.names {
				names[candidate.name] = candidate.kind
			}
			if names["bad_name"] != styleMethodName || names["some_bound"] != styleVariableName ||
				names["Card"] != styleTypeName || names["Item"] != styleTypeName || names["Wrapped"] != styleTypeName ||
				names["MAX_COUNT"] != styleConstantName {
				t.Errorf("unexpected declaration kinds: %+v", names)
			}
			for _, excluded := range []string{"external_name", "legacy_hook", "legacy_name", "framework-slot", "required_name", "data"} {
				if _, ok := names[excluded]; ok {
					t.Errorf("%q is an externally determined name", excluded)
				}
			}
			var numbers []string
			for _, candidate := range metrics.style.numbers {
				numbers = append(numbers, candidate.value)
				if raw := content[candidate.span.start:candidate.span.end]; raw != candidate.value {
					t.Errorf("unexpected physical range: got %q, want %q", raw, candidate.value)
				}
			}
			wantNumbers := []string{"-17", "0x2a", "19", "4", "23", "9.25", "29"}
			if !slices.Equal(numbers, wantNumbers) {
				t.Errorf("number facts: %q, want %q", numbers, wantNumbers)
			}
			comments := metrics.style.comments
			if len(comments) != 2 || !comments[0].documentation || comments[1].documentation ||
				content[comments[1].span.start:comments[1].span.end] != "/* FIXME: actual comment */" {
				t.Errorf("unexpected comment facts: %+v", comments)
			}
		})
	}
}

func TestStaticWebAmbientStyleEvidence(t *testing.T) {
	const source = "/// <reference types=\"node\" />\ndeclare function external_name(input: 41): 49;\n"
	metrics, err := parseTypeScriptMetrics(t.Context(), &review.SourceSnapshot{Path: "contract.d.ts", Content: source}, ".d.ts")
	if err != nil || !metrics.complete || len(metrics.style.names) > 0 || len(metrics.style.numbers) > 0 ||
		len(metrics.style.comments) != 1 || !metrics.style.comments[0].documentation {
		t.Fatalf("unexpected declaration file evidence: %+v %s %v", metrics.style, metrics.reason, err)
	}
}
