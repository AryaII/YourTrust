// Package admin: admin console: RBAC, approvals, config parameters (agent B, P1).
//
// Boundary rule (make lint-deps): other modules may use only what this package declares in api.go;
// this package may import internal/platform/... and the api.go of other modules, nothing else under internal/.
package admin
