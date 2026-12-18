package notification

import "github.com/AryaII/yourtrust/server/internal/platform/httpx"

// Module returns the registration of this module; cmd/api mounts it.
func Module() httpx.Module { return httpx.Module{Name: "notification", Register: register} }

// register adds this module's routes. Phase 0: none.
func register(_ *httpx.Routes) {}
