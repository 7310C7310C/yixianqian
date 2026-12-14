// Package activityview holds the pure user-facing activity projection and
// display/action rules shared by the HTTP layer.
//
// Its direct imports are limited to the standard library and internal/db; it
// must not depend on httpserver, App or net/http request handling, so the rules
// stay unit-testable without a server or database.
package activityview
