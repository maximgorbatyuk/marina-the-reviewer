//go:build probe_main_gos

package main

func main() {
	for _, s := range samples {
		s.show(gosScan)
	}
}
