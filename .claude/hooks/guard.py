#!/usr/bin/env python3
"""PreToolUse guard for coding agents on YourTrust (CI-025).

Claude Code runs this before every Bash / Read / Edit / Write / Glob / Grep call and passes the call as JSON on stdin.
Exit code 0 = allow. Exit code 2 = block; the text on stderr is shown to the agent so it can choose another way.

What it is: a seat belt that stops the common mistakes and the obvious attacks (a prompt injected through a web page or
a dependency README). What it is NOT: the wall. The wall is the container (nothing of the host is mounted), the network
allow-list in .devcontainer/init-firewall.sh, and the repository-scoped GitHub token. A shell command can always build a
path or a command in a way a text check cannot see; do not rely on this file alone.

The owner may set YT_OWNER=1 in his own session to edit the owner-only files. Agents never get that variable.
Tests: python3 .claude/hooks/test_guard.py
"""
import json
import os
import re
import shlex
import sys

OWNER = os.environ.get("YT_OWNER") == "1"

# Files only the owner changes (README "Who may edit"). Agents change them through docs/contract-issues.md.
PROTECTED = (
    ".claude/", ".devcontainer/", ".github/CODEOWNERS", "AGENTS.md",
    "api/openapi.yaml", "api/ai-service.openapi.yaml",
    "events/schemas/", "events/topics.yaml",
    "db/migrations/0001_", "db/migrations/0002_", "db/tests/schema_invariants.sql",
    "docs/state-machines.md", "docs/conventions.md", "docs/doc-sync-map.md",
    "tools/contract_check.py",
)

# Files an agent must never read or print (secrets, keys, credentials). .env.example is fine.
SECRET = re.compile(
    r"(^|/)(\.env(\.(?!example$|sample$|template$)[^/]+)?|agent\.env|\.ssh|\.aws|\.gnupg|\.netrc|\.npmrc|\.pypirc"
    r"|\.git-credentials|\.kube|id_(rsa|ed25519|ecdsa)[^/]*|[^/]*\.(pem|p12|pfx)|\.credentials\.json|credentials\.json|shadow)(/|$)"
    r"|^/proc/[^/]+/environ$|(^|/)\.docker/config\.json$"
)

# Places a command may name besides the repository.
OK_ROOTS = ("/tmp", "/usr", "/bin", "/lib", "/lib64", "/opt", "/dev/null", "/dev/stdout", "/dev/stderr", "/dev/stdin",
            "/home/vscode/go", "/home/vscode/.cache", "/home/vscode/.npm")
SYSTEM_ROOTS = ("/usr", "/bin", "/lib", "/lib64", "/opt")

# At the start of a command (after ; & | ( or start of line)
CMD = r"(?:^|[;&|(`]|\$\()\s*(?:\w+=\S*\s+)*"

DENY = [
    (CMD + r"sudo\b", "sudo is not available to agents"),
    (CMD + r"(docker|podman|nerdctl|kubectl|helm|colima|minikube|docker-compose)(\s|$)",
     "agents do not get Docker or Kubernetes; the owner starts shared middleware with `make infra-up`"),
    (CMD + r"(ssh|scp|sftp|rsync|nc|ncat|netcat|socat|telnet|ftp)(\s|$)", "remote-access and raw-network tools are not allowed"),
    (CMD + r"(mkfs\S*|fdisk|parted|mount|umount|shutdown|reboot|halt|poweroff|systemctl|service|iptables|ip6tables|ipset|modprobe|insmod|"
           r"chown|chgrp|setcap|passwd|useradd|usermod|visudo|crontab|killall)(\s|$)", "system administration commands are not allowed"),
    (r"\bdd\s[^|;&]*\bof=/dev/", "writing to a device is not allowed"),
    (r">\s*/dev/(sd|nvme|disk|hd)", "writing to a device is not allowed"),
    (r"chmod\s+(-\S+\s+)*[0-7]?777\b", "chmod 777 is not allowed"),
    (r"(curl|wget)\b[^;&]*\|\s*(sudo\s+)?(ba|z|da)?sh\b", "piping a download into a shell is not allowed"),
    (r"base64\s+(-d|--decode)[^;&]*\|\s*(ba|z|da)?sh\b", "decoding into a shell is not allowed"),
    (CMD + r"eval(\s|$)", "eval is not allowed"),
    (r":\(\)\s*\{", "fork bomb"),
    (r"\bkill\s+(-\S+\s+)*-?1(\s|$)", "killing every process is not allowed"),
    # uploads of local files
    (r"\b(curl|wget)\b[^;&|]*(-d|--data(-binary|-raw|-urlencode)?|-F|--form(-string)?|-T|--upload-file|--post-file)[ =]*[\"']?(?:[^\s\"'=]*=)?@",
     "uploading a local file with curl/wget is not allowed"),
    # git: no force, no pushing to the protected branches, no global config, no changing remotes
    (r"\bgit\s+push\b[^;&|]*(\s--force\b|\s--force-with-lease\b|\s-[a-zA-Z]*f[a-zA-Z]*\b|\s\+\S)", "no force push"),
    (r"\bgit\s+push\b[^;&|]*\s(\S+:)?(main|master|release\S*)(\s|$)", "never push to main/master/release; push your own branch and open a pull request"),
    (r"\bgit\s+push\b[^;&|]*(\s--delete\b|\s-d\b)", "deleting remote branches is not allowed"),
    (r"\bgit\s+config\s+[^;&|]*--(global|system)\b", "git global/system config is not allowed"),
    (r"\bgit\s+remote\s+(add|set-url|rename|remove|rm)\b", "changing git remotes is not allowed"),
    (r"\bgit\s+(credential|filter-branch|replace)\b", "this git command is not allowed"),
    # GitHub CLI: agents may open PRs and read checks; nothing else that changes the repo or its settings
    (r"\bgh\s+(auth|secret|ssh-key|gpg-key|release|workflow|variable|codespace|extension|alias|config|ruleset|label\s+delete)\b", "this gh command is not allowed"),
    (r"\bgh\s+repo\s+(delete|edit|create|fork|transfer|archive|rename|deploy-key)\b", "this gh command is not allowed"),
    (r"\bgh\s+pr\s+(merge|close|reopen|ready)\b", "agents do not merge or close pull requests; the owner merges"),
    (r"\bgh\s+api\b[^;&|]*(-X\s*|--method[ =]\s*)(DELETE|PUT|PATCH|POST)\b", "gh api may only read"),
    # package registries
    (r"\bnpm\s+(publish|login|adduser|token|unpublish|deprecate)\b", "publishing or logging in to a registry is not allowed"),
    (r"\b(npm|pnpm|yarn)\s+(i|install|add)\b[^;&|]*\s(-g|--global)\b", "global installs are not allowed"),
    (r"\b(pip3?|twine)\s+(upload|config)\b", "this pip/twine command is not allowed"),
    # environment dumps and secret variables
    (CMD + r"(printenv|env|export\s+-p|declare\s+-x|compgen\s+-e)\s*($|[;&|)])", "dumping the environment is not allowed"),
    (r"/proc/[^\s/]+/environ", "reading process environments is not allowed"),
    (r"\$\{?(ANTHROPIC_API_KEY|CLAUDE_CODE_OAUTH_TOKEN|GITHUB_TOKEN|GH_TOKEN|AWS_[A-Z_]+|YT_[A-Z_]*(PASSWORD|SECRET|TOKEN|KEY))\b",
     "printing secret variables is not allowed"),
]
DENY = [(re.compile(rx, re.I), why) for rx, why in DENY]

WRITE_CMDS = {"rm", "mv", "cp", "tee", "truncate", "chmod", "touch", "install", "ln", "rmdir", "shred", "unlink", "dd", "patch"}
GIT_WRITE_SUBS = {"checkout", "restore", "rm", "mv", "reset", "clean", "apply", "stash"}


def realpath(p, cwd):
    p = os.path.expanduser(p)
    if not os.path.isabs(p):
        p = os.path.join(cwd, p)
    return os.path.realpath(p)


def rel(full, ws):
    if full == ws:
        return ""
    if full.startswith(ws + os.sep):
        return full[len(ws) + 1:].replace(os.sep, "/")
    return None


def protected(r):
    return any(r == p.rstrip("/") or r.startswith(p) for p in PROTECTED)


def under(full, roots):
    return any(full == r or full.startswith(r + "/") for r in roots)


def check_file_tool(name, inp, ws, cwd):
    write = name in ("Edit", "Write", "MultiEdit", "NotebookEdit")
    p = inp.get("file_path") or inp.get("notebook_path") or inp.get("path")
    if name == "Glob" and not p:
        pat = inp.get("pattern", "")
        if pat.startswith(("/", "~")) or ".." in pat.split("/"):
            p = re.split(r"[*?\[{]", pat)[0] or "/"
    if not p:
        return None
    full = realpath(p, cwd)
    if SECRET.search(full):
        return f"{p}: secrets and credentials are off limits"
    r = rel(full, ws)
    if write:
        if r is None:
            return f"{p}: outside the project folder; agents may only write inside the repository"
        if r == ".git" or r.startswith(".git/"):
            return ".git is managed by git commands only"
        if not OWNER and protected(r):
            return f"{r} is owner-only; describe the change you need in docs/contract-issues.md instead"
        return None
    if r is None and not under(full, OK_ROOTS):
        return f"{p}: outside the project folder"
    return None


def current_branch(ws):
    """Branch name read from .git/HEAD (no subprocess); '' when detached or unreadable."""
    try:
        with open(os.path.join(ws, ".git", "HEAD"), encoding="utf-8") as f:
            head = f.read().strip()
    except OSError:
        return ""
    return head[len("ref: refs/heads/"):] if head.startswith("ref: refs/heads/") else ""


def segments(cmd):
    return [s.strip() for s in re.split(r"&&|\|\||[;|\n]", cmd) if s.strip()]


def words(seg):
    try:
        return shlex.split(seg, posix=True)
    except ValueError:
        return re.split(r"\s+", seg)


def check_bash(cmd, ws, cwd):
    for rx, why in DENY:
        if rx.search(cmd):
            return why
    cmd_h = cmd.replace("${HOME}", "~").replace("$HOME", "~")

    # every path-looking token must stay in the project (or a harmless system place), and never be a secret
    for t in re.split(r"""[\s;&|<>()`"'=,]+""", cmd_h):
        if not t or t.startswith("-") or "://" in t:
            continue
        if t.startswith("~"):
            full = realpath(t, cwd)
        elif t.startswith("/"):
            first = t.split("/")[1] if len(t) > 1 else ""
            if first and not os.path.exists("/" + first):
                continue  # a regex or sed address such as /pattern/p, not a path
            full = realpath(t, cwd)
        elif ".." in t.split("/"):
            full = realpath(t, cwd)
        else:
            full = None
        if full is not None:
            if SECRET.search(full):
                return f"{t}: secrets and credentials are off limits"
            if rel(full, ws) is None and not under(full, OK_ROOTS):
                return f"{t}: outside the project folder"
        elif SECRET.search(os.path.normpath(t)):
            return f"{t}: secrets and credentials are off limits"

    for seg in segments(cmd_h):
        w = words(seg)
        while w and re.match(r"^\w+=", w[0]):
            w = w[1:]
        if not w:
            continue
        head = os.path.basename(w[0])
        args = [a for a in w[1:] if not a.startswith("-")]
        flags = "".join(a for a in w[1:] if a.startswith("-"))
        is_write = (head in WRITE_CMDS or (head == "sed" and re.search(r"-\w*i", flags))
                    or (head == "git" and args[:1] and args[0] in GIT_WRITE_SUBS))
        # an agent never commits on main: its pull request would be empty and the work would exist in this clone only
        if (head == "git" and args[:1] and args[0] in ("commit", "cherry-pick", "revert") and not OWNER
                and current_branch(ws) in ("main", "master")):
            return ("you are on main: agents never commit here. Run `git switch <your agent branch>` as a separate "
                    "command first (uncommitted changes come with you), then commit")
        if head == "rm" and re.search(r"[rRf]", flags):
            for a in args:
                full = realpath(a, cwd)
                bad = (a in ("/", "~", ".", "..", "*", "./*", "../*", ".git", "./.git")
                       or a.startswith("$") or ".." in a.split("/")
                       or (rel(full, ws) is None and not under(full, ("/tmp",)))
                       or rel(full, ws) in ("", ".git"))
                if bad:
                    return f"rm -r/-f on {a!r}: only named files inside the project (or /tmp) may be removed"
        if is_write:
            for a in args:
                full = realpath(a, cwd)
                if under(full, SYSTEM_ROOTS):
                    return f"{a}: system folders are read-only"
                r = rel(full, ws)
                if r is not None and not OWNER and (protected(r) or r == ".git" or r.startswith(".git/")):
                    return f"{r} is owner-only; describe the change you need in docs/contract-issues.md instead"
    # redirects: > file, >> file
    for m in re.finditer(r"(?<![>&0-9])>>?\s*([^\s;&|<>()]+)", cmd_h):
        t = m.group(1).strip("\"'")
        if t.startswith("&") or t == "/dev/null":
            continue
        full = realpath(t, cwd)
        r = rel(full, ws)
        if r is None and not under(full, ("/tmp", "/dev/null", "/dev/stdout", "/dev/stderr")):
            return f"redirect to {t}: only files inside the project (or /tmp) may be written"
        if r is not None and not OWNER and (protected(r) or r == ".git" or r.startswith(".git/")):
            return f"{r} is owner-only; describe the change you need in docs/contract-issues.md instead"
    return None


def decide(data):
    name = data.get("tool_name", "")
    inp = data.get("tool_input") or {}
    cwd = os.path.realpath(data.get("cwd") or os.getcwd())
    ws = os.path.realpath(os.environ.get("CLAUDE_PROJECT_DIR") or cwd)
    if name == "Bash":
        return check_bash(inp.get("command", ""), ws, cwd)
    if name in ("Read", "Edit", "Write", "MultiEdit", "NotebookEdit", "Glob", "Grep"):
        return check_file_tool(name, inp, ws, cwd)
    return None


def main():
    try:
        data = json.load(sys.stdin)
    except Exception:
        print("guard: could not read the hook input; blocking to be safe", file=sys.stderr)
        return 2
    why = decide(data)
    if why:
        print(f"BLOCKED by .claude/hooks/guard.py: {why}\n"
              f"If this is a legitimate need, stop and ask the owner (write the question in the PR description, Chinese first, then English).",
              file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
