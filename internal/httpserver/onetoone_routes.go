package httpserver

import "net/http"

func init() { registerModule(registerOnetoone) }

func registerOnetoone(a *App, mux *http.ServeMux) {
}

func onetooneRoundInList(round int, rounds []int) bool {
	for _, value := range rounds {
		if value == round {
			return true
		}
	}
	return false
}
