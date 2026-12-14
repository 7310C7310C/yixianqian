// Package points holds the dependency-free points rules shared by the DB and
// HTTP layers: the config values/specs, persisted status labels, and the pure
// decisions (phone normalization, invite rewards, redemption prices and the
// priority-refund window).
//
// It must stay a leaf: the standard library only, no DB or HTTP imports, so the
// rules can be tested and reused without a database or a server.
package points
