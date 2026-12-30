package staticanalysis

import (
	"context"
	"strings"
)

func previousTextLines(ctx context.Context, edits *textEdits, block textEdit) map[string]textLineOccurrences {
	groups := map[string]textLineOccurrences{}
	for i := block.beforeStart; i < block.beforeEnd; i++ {
		if ctx.Err() != nil {
			return nil
		}
		if core := strings.Trim(edits.before[i].value, " \t"); core != "" && !edits.used[i] {
			group := groups[core]
			group.before = append(group.before, i)
			groups[core] = group
		}
	}
	return groups
}

func matchReindentedLines(ctx context.Context, edits *textEdits, block textEdit) {
	groups := previousTextLines(ctx, edits, block)
	if len(groups) == 0 {
		return
	}
	for i := block.afterStart; i < block.afterEnd; i++ {
		if ctx.Err() != nil {
			return
		}
		core := strings.Trim(edits.after[i].value, " \t")
		if group, ok := groups[core]; ok && edits.matches[i] == newTextLine {
			group.after = append(group.after, i)
			groups[core] = group
		}
	}
	for _, group := range groups {
		if len(group.before) == 1 && len(group.after) == 1 {
			edits.match(group.before[0], group.after[0])
		}
	}
}

func matchReflowedGoLiterals(ctx context.Context, edits *textEdits, block textEdit) {
	if block.afterEnd-block.afterStart < 3 {
		return
	}
	groups := previousTextLines(ctx, edits, block)
	if len(groups) == 0 {
		return
	}
	collectGoReflows(ctx, edits, block, groups)
	for _, group := range groups {
		if len(group.before) == 1 && len(group.after) == 1 {
			if edits.reflowOrigins == nil {
				edits.reflowOrigins = map[int]int{}
			}
			edits.reflowOrigins[group.after[0]] = group.before[0]
		}
	}
}

func collectGoReflows(ctx context.Context, edits *textEdits, block textEdit, groups map[string]textLineOccurrences) {
	for i := block.afterStart + 1; i+1 < block.afterEnd; i++ {
		if ctx.Err() != nil {
			return
		}
		if edits.matches[i] != newTextLine {
			continue
		}
		key := goLiteralBeforeReflow(edits.after[i-1 : i+2])
		if group, ok := groups[key]; ok {
			group.after = append(group.after, i)
			groups[key] = group
		}
	}
}

func goLiteralBeforeReflow(lines []textLine) string {
	open := strings.Trim(lines[0].value, " \t")
	if !strings.HasSuffix(open, "{") || strings.Trim(lines[2].value, " \t") != "}" {
		return ""
	}
	// A multiline Go literal adds a trailing comma before its closing brace.
	fields, ok := strings.CutSuffix(strings.Trim(lines[1].value, " \t"), ",")
	if !ok || fields == "" {
		return ""
	}
	return open + fields + "}"
}
