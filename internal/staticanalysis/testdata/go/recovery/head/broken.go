package example

func broken() {
	var = 1
}

func recovered(value int) int {
	if value > 0 {
		return value
	}
	return 0
}
