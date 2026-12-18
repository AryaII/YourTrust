"""`X-Internal-Token` check (api/ai-service.openapi.yaml). Fails closed: no configured token -> every call refused."""

from __future__ import annotations

import hmac
from typing import Annotated

from fastapi import Header, HTTPException, Request, status


def require_internal_token(request: Request, x_internal_token: Annotated[str | None, Header()] = None) -> None:
    expected: str = request.app.state.settings.internal_token
    if not expected or not x_internal_token or not hmac.compare_digest(x_internal_token, expected):
        raise HTTPException(status_code=status.HTTP_401_UNAUTHORIZED, detail="missing or wrong X-Internal-Token")
