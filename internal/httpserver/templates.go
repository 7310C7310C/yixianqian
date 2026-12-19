//go:generate go run ../../tools/assetversion

package httpserver

import (
	"bytes"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"

	"github.com/7310C7310C/yixianqian/internal/db"
	webassets "github.com/7310C7310C/yixianqian/web"
)

// PageData is the common template payload. Handlers fill only what they need.
type PageData struct {
	Title     string
	User      *db.User
	CSRFToken string
	Error     string
	Notice    string
	// Data is an optional page-specific payload. Feature modules should use
	// this instead of growing PageData for every page, which keeps parallel
	// work from conflicting in this shared file.
	Data      any
	ActiveNav string
	PageCSS   string
	// PublicLanding marks the anonymous English-only landing page. The layout
	// renders it without the Chinese shell header / skip link and drops the
	// 「· 一线牵」 title suffix.
	PublicLanding bool
	// ScanSafe marks an anonymous (or scan-sensitive) page that must not ship
	// Chinese copy in its HTML, CSS or JS. The layout drops the Chinese shell
	// chrome and loads the ASCII-only home.css/auth.css pair; Chinese copy is
	// injected by /static/public-copy.js.
	ScanSafe bool
	// CopyPage selects the public-copy.js copy table (ASCII value). When set,
	// the layout loads public-copy.js and exposes the value as
	// <body data-copy-page>.
	CopyPage string
	// CopyJSON carries a per-request, ASCII-only (all non-ASCII escaped as
	// \uXXXX) JSON copy catalog for pages whose copy is generated on the server
	// (currently /register). The layout exposes it as <body data-copy-json> and
	// loads /static/register.js to inject it.
	CopyJSON string
	// LoginOpen opens the landing-page login dialog. The login page was merged
	// into the anonymous home page; old /login links 303 to /?login=1.
	LoginOpen bool
	// LoginError is a fixed error code rendered by home.js (never free text,
	// so the landing page stays Han-free).
	LoginError string
	// LoginNotice is a fixed notice code (logged_out / activated).
	LoginNotice string
	// ErrorCode selects the public-copy.js error table on the scan-safe public
	// error page; publicErrorData repeats it for template assertions.
	ErrorCode string
	// FeishuURL 是飞书版入口；render 会为所有页面填入默认值，模板无需区分
	// GET/POST 渲染路径。
	FeishuURL string
	// LandingCSS / LandingJS are the inlined ASCII-only landing styles and
	// copy-injection script. Public landing pages no longer make three extra
	// cross-ocean requests for home.css/register.css/home.js.
	LandingCSS template.CSS
	LandingJS  template.JS
}

var (
	landingInlineOnce sync.Once
	landingInlineCSS  template.CSS
	landingInlineJS   template.JS
	landingInlineErr  error
)

// loadLandingInlineAssets returns home.css + register.css + home.js joined for
// inline embedding on the anonymous landing page. All three are ASCII-only
// (home.js uses \uXXXX escapes), so the scan-resistance contract is unchanged.
func loadLandingInlineAssets() (template.CSS, template.JS, error) {
	landingInlineOnce.Do(func() {
		var css bytes.Buffer
		for _, name := range []string{"static/home.css", "static/register.css"} {
			data, err := fs.ReadFile(webassets.FS, name)
			if err != nil {
				landingInlineErr = fmt.Errorf("read %s: %w", name, err)
				return
			}
			css.Write(data)
			css.WriteByte('\n')
		}
		js, err := fs.ReadFile(webassets.FS, "static/home.js")
		if err != nil {
			landingInlineErr = fmt.Errorf("read static/home.js: %w", err)
			return
		}
		landingInlineCSS = template.CSS(css.String())
		landingInlineJS = template.JS(js)
	})
	return landingInlineCSS, landingInlineJS, landingInlineErr
}

// Templates holds one cloned template set per page so each page can define its
// own "content" block while sharing the layout.
type Templates struct {
	pages map[string]*template.Template
}

// LoadTemplates parses embedded templates once at startup.
func LoadTemplates() (*Templates, error) {
	base, err := template.New("layout").Funcs(template.FuncMap{
		"assetVersion": func() string { return assetVersion },
	}).ParseFS(webassets.FS,
		"templates/layout.tmpl",
		"templates/partials/*.tmpl",
	)
	if err != nil {
		return nil, fmt.Errorf("httpserver: parse base templates: %w", err)
	}

	pageFiles, err := fs.Glob(webassets.FS, "templates/pages/*.tmpl")
	if err != nil {
		return nil, fmt.Errorf("httpserver: list page templates: %w", err)
	}
	if len(pageFiles) == 0 {
		return nil, fmt.Errorf("httpserver: no page templates found")
	}

	out := &Templates{pages: make(map[string]*template.Template, len(pageFiles))}
	for _, file := range pageFiles {
		name := strings.TrimSuffix(path.Base(file), ".tmpl")
		clone, err := base.Clone()
		if err != nil {
			return nil, fmt.Errorf("httpserver: clone templates for %s: %w", name, err)
		}
		if _, err := clone.ParseFS(webassets.FS, file); err != nil {
			return nil, fmt.Errorf("httpserver: parse page %s: %w", name, err)
		}
		out.pages[name] = clone
	}
	return out, nil
}

// Render executes the layout with the page's content block.
func (t *Templates) Render(w io.Writer, page string, data PageData) error {
	tpl, ok := t.pages[page]
	if !ok {
		return fmt.Errorf("httpserver: unknown page %q", page)
	}
	return tpl.ExecuteTemplate(w, "layout", data)
}

// HasPage reports whether a named page template was loaded.
func (t *Templates) HasPage(page string) bool {
	_, ok := t.pages[page]
	return ok
}

// renderPage buffers output so a template failure cannot emit a half page.
func (a *App) renderPage(w io.Writer, page string, data PageData) []byte {
	var buf bytes.Buffer
	if err := a.tpl.Render(&buf, page, data); err != nil {
		a.log.Error("render template failed", "page", page, "error", err)
		return nil
	}
	return buf.Bytes()
}
