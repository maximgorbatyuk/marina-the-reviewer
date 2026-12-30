package main

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestReviewLongToken(t *testing.T) {
	for _, s := range samples[:5] {
		t.Run(s.name, func(t *testing.T) {
			p := setup(t, s.lang())
			text := append([]byte("//"), bytes.Repeat([]byte("x"), 4<<20-3)...)
			text = append(text, '\n')
			deadline := time.Millisecond
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			start := time.Now()
			tree, err := p.Parse(ctx, text, nil)
			elapsed := time.Since(start)
			if tree != nil {
				tree.Close()
			}
			t.Logf("input=%d deadline=%s elapsed=%s context=%v tree=%t err=%v", len(text), deadline, elapsed, ctx.Err(), tree != nil, err)
		})
	}
}
