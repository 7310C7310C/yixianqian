// Package adminview holds the pure admin activity workbench rules shared by
// the HTTP layer: editable statuses, roster filter/pagination URLs, broadcast
// recipient selection and signed broadcast preview tokens.
//
// Its direct imports are limited to the standard library and internal/db; it
// must not depend on httpserver, App or net/http request handling, so the rules
// stay unit-testable without a server or database.
package adminview
