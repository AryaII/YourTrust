// Package ai: requests to and results from ai-service; AI output is advice, never an action.
//
// Boundary rule (make lint-deps): other modules may use only what this package declares in api.go;
// this package may import internal/platform/... and the api.go of other modules, nothing else under internal/.
package ai
