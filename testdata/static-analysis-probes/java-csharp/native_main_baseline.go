//go:build probe_main_baseline

package main

func main() {
	for _, s := range samples {
		println(s.name, len(s.input))
	}
}
