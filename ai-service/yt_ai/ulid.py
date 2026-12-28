"""ULIDs for ids that ai-service creates itself (today only `ai.verify_completed.payload.trace_id`).

48-bit milliseconds since the epoch, then 80 random bits, Crockford base32, 26 characters (the contract's `ulid`
pattern). No dependency: the encoding is 15 lines.
"""

from __future__ import annotations

import os
from datetime import datetime

ALPHABET = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"


def new_ulid(now: datetime, random: bytes | None = None) -> str:
    ms = int(now.timestamp() * 1000)
    if not 0 <= ms < 1 << 48:
        raise ValueError("time outside the ULID range")
    rnd = random if random is not None else os.urandom(10)
    if len(rnd) != 10:
        raise ValueError("ULID randomness must be 10 bytes")
    n = (ms << 80) | int.from_bytes(rnd, "big")
    return "".join(ALPHABET[(n >> (5 * i)) & 31] for i in range(25, -1, -1))
