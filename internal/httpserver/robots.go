package httpserver

import "net/http"

const robotsTxt = "User-agent: *\nDisallow: /app\nDisallow: /admin\nDisallow: /legacy/\nDisallow: /media/\nAllow: /\n"

// handleRobots serves the public, ASCII-only robots.txt. The crawler rules
// keep authenticated app/admin/API/media paths out of indexes while allowing
// the anonymous landing page and static assets.
func (a *App) handleRobots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(robotsTxt))
}
