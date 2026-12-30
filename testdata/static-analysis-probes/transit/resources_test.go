package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/xo/transit/grammars/javascript"
	"github.com/xo/transit/grammars/rust"
)

func TestResourceEdges(t *testing.T) {
	t.Run("small_cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		p := setup(t, javascript.Language())
		tree, err := p.Parse(ctx, []byte("const a = 1;"), nil)
		if tree != nil {
			defer tree.Close()
		}
		t.Logf("returned tree=%t, error=%v", tree != nil, err)
	})
	t.Run("near_limit_raw_string", func(t *testing.T) {
		p := setup(t, rust.Language())
		head, tail := "const A: &str = r#\"", "\"#;\n"
		input := []byte(head + strings.Repeat("a", 4*1024*1024-len(head)-len(tail)) + tail)
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		start := time.Now()
		tree, err := p.Parse(ctx, input, nil)
		if tree != nil {
			defer tree.Close()
		}
		t.Logf("input=%d elapsed=%s returned tree=%t, error=%v, context error=%v",
			len(input), time.Since(start), tree != nil, err, ctx.Err())
	})
}
