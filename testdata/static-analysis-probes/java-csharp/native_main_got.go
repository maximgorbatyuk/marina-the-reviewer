//go:build probe_main_got

package main

func main() {
	for _, s := range samples {
		s.show(gotScan)
	}
}
