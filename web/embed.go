// Package webassets embeds the server-rendered templates and static assets.
package webassets

import "embed"

//go:generate go run ../tools/static_brotli

// FS contains templates/ and static/, including the generated .br siblings.
//
//go:embed templates/*.tmpl templates/pages/*.tmpl templates/partials/*.tmpl static/*
var FS embed.FS
