package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/odvcencio/gotreesitter"
)

func TestParserEvidence(t *testing.T) {
	for _, candidate := range []struct {
		name string
		scan func(sample) result
	}{{"got", gotScan}, {"gos", gosScan}} {
		t.Run(candidate.name, func(t *testing.T) {
			expect := func(s sample, hasError bool, kind, condition string, start, end uint32) {
				t.Helper()
				res := candidate.scan(s)
				if res.hasError != hasError || res.early {
					t.Fatalf("%s state: errors=%v partial=%v %s", s.name, res.hasError, res.early, res.reason)
				}
				for _, got := range res.hits {
					if got.kind == kind && got.condition == condition && got.start == start && got.end == end {
						return
					}
				}
				t.Errorf("%s lacks %s %q at %d..%d", s.name, kind, condition, start, end)
			}
			java := samples[0]
			expect(java, false, "compact_constructor_declaration", "", 48, 124)
			expect(java, false, "constructor_declaration", "", 130, 177)
			expect(java, false, "method_declaration", "", 183, 674)
			expect(java, false, "method_declaration", "", 680, 705)
			expect(java, false, "class_declaration", "", 711, 779)
			expect(java, false, "lambda_expression", "", 365, 448)
			expect(java, false, "if_statement", "(x > 1)", 384, 404)
			expect(java, false, "switch_expression", "(n)", 483, 594)
			expect(java, false, "catch_clause", "", 606, 668)
			expect(java, false, "string_literal", "", 257, 310)
			ifs := 0
			for _, found := range candidate.scan(java).hits {
				if found.kind == "if_statement" {
					ifs++
				}
			}
			if ifs != 2 {
				t.Errorf("expected two executable Java if statements; got %d", ifs)
			}
			expect(samples[1], true, "method_declaration", "", 57, 132)
			expect(samples[1], true, "if_statement", "(n > 0)", 88, 108)
			expect(samples[3], true, "ERROR", "", 2, 8)

			csharp := samples[4]
			expect(csharp, false, "class_declaration", "", 14, 689)
			expect(csharp, false, "constructor_declaration", "", 74, 122)
			expect(csharp, false, "constructor_declaration", "", 127, 179)
			expect(csharp, false, "property_declaration", "", 184, 218)
			expect(csharp, false, "method_declaration", "", 224, 654)
			expect(csharp, false, "method_declaration", "", 659, 687)
			expect(csharp, false, "interpolated_string_expression", "", 318, 346)
			expect(csharp, false, "local_function_statement", "", 356, 443)
			expect(csharp, false, "if_statement", "n > 0", 387, 407)
			expect(csharp, false, "conditional_expression", "item is int value", 483, 512)
			expect(csharp, false, "catch_clause", "", 588, 648)
			expect(samples[5], true, "method_declaration", "", 57, 132)
			expect(samples[5], true, "if_statement", "n > 0", 88, 108)
			expect(samples[6], true, "local_function_statement", "", 104, 165)
			expect(samples[6], true, "if_statement", "n > 0", 129, 149)
			expect(samples[7], false, "global_statement", "", 14, 44)
			expect(samples[7], false, "local_function_statement", "", 45, 106)
			expect(samples[7], false, "if_statement", "n > 0", 70, 90)

			// Pin the known false coverage separately from legitimate parser recovery.
			unicode := candidate.scan(samples[2])
			if unicode.hasError || unicode.early {
				t.Fatalf("expected raw parser to silently accept Unicode comment case: %+v", unicode)
			}
			for _, found := range unicode.hits {
				if found.kind == "if_statement" {
					t.Errorf("Java Unicode limitation changed: got %+v", found)
				}
			}
			expect(csharp, false, "conditional_expression", "0", 545, 576)
			expect(samples[6], true, "ERROR", "", 0, 58)
		})
	}
}

func TestGotBounds(t *testing.T) {
	for _, s := range []sample{samples[0], samples[4]} {
		t.Run(s.name, func(t *testing.T) {
			payload := []byte(strings.Repeat(s.input, 4096))
			for _, trial := range []struct {
				reason    gotreesitter.ParseStopReason
				configure func(*gotreesitter.Parser)
			}{
				{gotreesitter.ParseStopCancelled, func(p *gotreesitter.Parser) {
					stop := uint32(1)
					p.SetCancellationFlag(&stop)
				}},
				{gotreesitter.ParseStopNodeLimit, func(p *gotreesitter.Parser) {
					p.SetParseWorkLimits(gotreesitter.ParseWorkLimits{NodeLimit: 5})
				}},
				{gotreesitter.ParseStopIterationLimit, func(p *gotreesitter.Parser) {
					p.SetParseWorkLimits(gotreesitter.ParseWorkLimits{IterationLimit: 5})
				}},
				{gotreesitter.ParseStopMemoryBudget, func(p *gotreesitter.Parser) {
					p.SetMemoryBudgetBytes(512)
				}},
				{gotreesitter.ParseStopTimeout, func(p *gotreesitter.Parser) {
					p.SetTimeoutMicros(1)
				}},
			} {
				t.Run(string(trial.reason), func(t *testing.T) {
					p, _ := gotParser(s)
					trial.configure(p)
					tree, err := p.ParseStrict(payload)
					if tree != nil {
						defer tree.Release()
					}
					var stopped *gotreesitter.ParseStoppedEarlyError
					if !errors.As(err, &stopped) || stopped.Reason != trial.reason {
						t.Fatalf("expected %s stop, got tree=%v error=%v", trial.reason, tree != nil, err)
					}
				})
			}
		})
	}
}
