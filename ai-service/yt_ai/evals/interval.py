"""Two report-only helpers of the eval summary lines (owner brief 2027-01-02 (2), item 3).

- `wilson95(k, n)`: the 95 % Wilson score interval of a proportion k/n, printed next to verify's `stance_accuracy`
  and the pre-check's `agreement`. It says how far a figure of a small set can move by chance (with 32 samples,
  30/32 is about 0.80 to 0.98). **Report only**: never a gate, never an exit code.
- `file_sha256(path)`: the SHA-256 of an evals file's bytes, printed on the summary line as `samples_sha256`, so a
  row of `evals/RESULTS.md` can be checked against the file a run read (`sha256sum evals/<file>` gives the same).
"""

from __future__ import annotations

import hashlib
import math
from pathlib import Path

Z95 = 1.959963984540054  # the two-sided 95 % quantile of the standard normal distribution


def wilson95(k: int, n: int) -> list[float] | None:
    """[low, high] rounded to 4 places; None when n is 0 (no samples, no interval)."""
    if n <= 0:
        return None
    if not 0 <= k <= n:
        raise ValueError(f"wilson95: k={k} outside 0..{n}")
    p = k / n
    z2 = Z95 * Z95
    centre = (p + z2 / (2 * n)) / (1 + z2 / n)
    half = Z95 * math.sqrt(p * (1 - p) / n + z2 / (4 * n * n)) / (1 + z2 / n)
    # max/min: keep 0 and 1 exact where floating point lands a hair outside
    return [round(max(0.0, centre - half), 4), round(min(1.0, centre + half), 4)]


def file_sha256(path: Path) -> str:
    """Hex SHA-256 of the file's bytes (the whole file, comments included, whatever `--ids` selects)."""
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 16), b""):
            h.update(chunk)
    return h.hexdigest()
