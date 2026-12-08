package engine

// Progress describes the current stage of a review execution.
type Progress struct {
	Stage, Role, Model, Text  string
	Attempt, Completed, Total int
}

func progressCounts(works []work) (int, int) {
	completed, total := 0, 0
	for _, w := range works {
		if w.Superseded {
			continue
		}
		total++
		if w.Result != nil || w.Failure != "" {
			completed++
		}
	}
	return completed, total
}
