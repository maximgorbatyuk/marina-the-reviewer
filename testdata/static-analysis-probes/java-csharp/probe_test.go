package main

import (
	"testing"
)

func TestDump(t *testing.T) {
	for _, probe := range []struct {
		name string
		scan func(sample) result
	}{{"got", gotScan}, {"gos", gosScan}} {
		t.Run(probe.name, func(t *testing.T) {
			for _, s := range samples {
				s.show(probe.scan)
			}
		})
	}
}

func BenchmarkGot(b *testing.B) {
	for _, s := range samples {
		b.Run(s.name, func(b *testing.B) {
			p, _ := gotParser(s)
			src := []byte(s.input)
			b.SetBytes(int64(len(src)))
			b.ReportAllocs()
			for b.Loop() {
				tree, err := p.Parse(src)
				if err != nil {
					b.Fatal(err)
				}
				if tree.ParseStoppedEarly() {
					b.Fatal(tree.ParseStopReason())
				}
				tree.Release()
			}
		})
	}
}

func BenchmarkGos(b *testing.B) {
	for _, s := range samples {
		b.Run(s.name, func(b *testing.B) {
			p := gosParser(s)
			src := []byte(s.input)
			b.SetBytes(int64(len(src)))
			b.ReportAllocs()
			for b.Loop() {
				p.ParseBudget(src, 100000).Close()
			}
		})
	}
}
