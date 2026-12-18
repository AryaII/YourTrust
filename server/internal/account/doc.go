// Package account: registration, login, tokens, profile (agent B).
//
// Boundary rule (make lint-deps): other modules may use only what this package declares in api.go;
// this package may import internal/platform/... and the api.go of other modules, nothing else under internal/.
package account
