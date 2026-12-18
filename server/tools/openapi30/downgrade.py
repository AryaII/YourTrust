#!/usr/bin/env python3
"""Write an OpenAPI 3.0 copy of an OpenAPI 3.1 file, only for code generators that do not read 3.1 (oapi-codegen).

The contract (api/openapi.yaml) stays 3.1 and is never edited; the output is a build artefact in a temp/ignored path.
Conversions: `type: [T, "null"]` -> `type: T, nullable: true`; `oneOf/anyOf: [X, {type: "null"}]` -> `allOf: [X], nullable: true`;
`examples: [...]` on schemas -> `example`; `const: v` -> `enum: [v]`; `openapi: 3.1.x` -> `3.0.3`.
Usage: python3 downgrade.py <in.yaml> <out.yaml>
"""
import sys

import yaml


def is_null(s):
    return isinstance(s, dict) and s.get("type") == "null" and len(s) == 1


def conv(x):
    if isinstance(x, list):
        return [conv(v) for v in x]
    if not isinstance(x, dict):
        return x
    out = {k: conv(v) for k, v in x.items()}
    t = out.get("type")
    if isinstance(t, list):
        rest = [y for y in t if y != "null"]
        if "null" in t:
            out["nullable"] = True
        if len(rest) == 1:
            out["type"] = rest[0]
        else:
            out.pop("type")
    for key in ("oneOf", "anyOf"):
        alts = out.get(key)
        if isinstance(alts, list) and any(is_null(a) for a in alts):
            rest = [a for a in alts if not is_null(a)]
            out.pop(key)
            out["nullable"] = True
            if len(rest) == 1:
                out["allOf"] = rest
            else:
                out[key] = rest
    if "const" in out and not isinstance(out.get("const"), dict):
        out["enum"] = [out.pop("const")]
    if isinstance(out.get("examples"), list):  # schema examples (3.1); media-type examples are a map and stay
        ex = out.pop("examples")
        if ex:
            out["example"] = ex[0]
    return out


def main():
    src, dst = sys.argv[1], sys.argv[2]
    with open(src, encoding="utf-8") as f:
        doc = yaml.safe_load(f)
    doc = conv(doc)
    doc["openapi"] = "3.0.3"
    doc.pop("webhooks", None)
    with open(dst, "w", encoding="utf-8") as f:
        yaml.safe_dump(doc, f, allow_unicode=True, sort_keys=False)


if __name__ == "__main__":
    main()
