package httpserver

func onetooneRoundInList(round int, rounds []int) bool {
	for _, value := range rounds {
		if value == round {
			return true
		}
	}
	return false
}
