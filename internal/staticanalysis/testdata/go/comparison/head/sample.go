package example

func score(value int, enabled bool) int {
	// An if in a comment is not a branch.
	label := "if"
	adjust := func(n int) int { return n + len(label) }
	if enabled {
		return adjust(value)
	}
	return value
}

func moved() int { return 42 }

func baseline() int { return 1 }
