#!/usr/bin/env python3
"""End of life one rhdh-must-gather release branch.

Removes the branch from every hardcoded matrix in
.github/workflows/nightly.yaml, deletes the now-dead conditionals
(if: matrix.branch != '<branch>') and the comments that explain the
branch's quirks, and updates .github/renovate.json: an existing
packageRules entry scoped exactly to the branch is removed because the
appended end-of-life rule disables all updates for it.

The caller names the branch; no assumption is made about release cadence
or how many streams are supported in parallel. The branch must exist on
the queried remote (--remote, origin by default), and the stream must
have shipped at least one x.y.* release tag.

Never stages, commits, fetches, pushes, or opens a pull request.
Dry-run by default; pass --write to apply the edits. JSON goes to stdout;
the log goes to stderr.
"""

from __future__ import annotations

import argparse
import difflib
import json
import re
import subprocess
import sys
from pathlib import Path

RELEASE_BRANCH = re.compile(r"^release-[0-9]+\.[0-9]+$")
BARE_BRANCH_VERSION = re.compile(r"^[0-9]+\.[0-9]+$")
FULL_VERSION = re.compile(r"^[0-9]+\.[0-9]+\.[0-9]+$")

NIGHTLY_FILE = ".github/workflows/nightly.yaml"
RENOVATE_FILE = ".github/renovate.json"


def log(message: str) -> None:
    print(message, file=sys.stderr)


def die(message: str, code: int = 2) -> None:
    log(f"error: {message}")
    raise SystemExit(code)


def normalize_branch(value: str) -> str:
    if RELEASE_BRANCH.fullmatch(value):
        return value
    if BARE_BRANCH_VERSION.fullmatch(value):
        return f"release-{value}"
    if FULL_VERSION.fullmatch(value):
        # EOL x.y.z is the same as EOL x.y: every z-stream tag belongs to
        # the same release-x.y branch.
        return f"release-{value.rsplit('.', 1)[0]}"
    die(f"not a release branch (expected release-x.y, x.y, or x.y.z): {value}")


def validate_branch(root: Path, branch: str, remote: str) -> None:
    minor = branch.removeprefix("release-")
    result = subprocess.run(
        ["git", "-C", str(root), "ls-remote", remote, f"refs/heads/{branch}"],
        check=False,
        capture_output=True,
        text=True,
    )
    if result.returncode != 0:
        die(f"could not query {remote} branches: {result.stderr.strip()}")
    if not result.stdout.strip():
        die(f"branch {branch} does not exist on {remote}")
    result = subprocess.run(
        ["git", "-C", str(root), "ls-remote", remote, f"refs/tags/{minor}.*"],
        check=False,
        capture_output=True,
        text=True,
    )
    if result.returncode != 0:
        die(f"could not query {remote} tags: {result.stderr.strip()}")
    if not result.stdout.strip():
        die(f"no {minor}.* release tag on {remote}; {branch} has not shipped a release")


def apply_edit(root: Path, relpath: str, new_text: str, write: bool) -> bool:
    path = root / relpath
    old_text = path.read_text()
    if old_text == new_text:
        log(f"unchanged  {relpath}")
        return False
    log(f"update     {relpath}")
    if write:
        path.write_text(new_text)
    else:
        sys.stderr.writelines(
            difflib.unified_diff(
                old_text.splitlines(keepends=True),
                new_text.splitlines(keepends=True),
                fromfile=relpath,
                tofile=f"{relpath} (new)",
            )
        )
    return True


def edit_nightly(root: Path, branch: str, write: bool) -> bool:
    entry = re.compile(r"^[ \t]*-[ \t]*" + re.escape(branch) + r"[ \t]*$")
    dead_if = re.compile(
        r"^[ \t]*if:[ \t]*matrix\.branch[ \t]*!=[ \t]*['\"]"
        + re.escape(branch)
        + r"['\"][ \t]*$"
    )
    dead_comment = re.compile(
        r"^[ \t]*#.*(?<![\w.-])" + re.escape(branch) + r"(?![\w.-])"
    )
    path = root / NIGHTLY_FILE
    lines = path.read_text().splitlines(keepends=True)
    removes: set[int] = set()
    matrix_hit = False
    i = 0
    while i < len(lines):
        if re.match(r"^[ \t]*branch:[ \t]*$", lines[i]):
            j = i + 1
            block: list[int] = []
            while j < len(lines) and (
                re.match(r"^[ \t]*-[ \t]*\S", lines[j])
                or re.match(r"^[ \t]*#", lines[j])
            ):
                if re.match(r"^[ \t]*-[ \t]*\S", lines[j]):
                    block.append(j)
                j += 1
            hits = [k for k in block if entry.match(lines[k])]
            if hits:
                matrix_hit = True
                if len(block) == len(hits):
                    log(f"warning: {NIGHTLY_FILE} would have an empty matrix; left unchanged, fix it by hand")
                    return False
                removes.update(hits)
            i = j
        else:
            i += 1
    for k, line in enumerate(lines):
        if dead_if.match(line) or dead_comment.match(line):
            removes.add(k)
    if not matrix_hit and not removes:
        log(f"no nightly references for {branch} (already removed)")
        return False
    new_text = "".join(line for k, line in enumerate(lines) if k not in removes)
    return apply_edit(root, NIGHTLY_FILE, new_text, write)


def find_package_rules_end(lines: list[str]) -> int | None:
    depth = 0
    started = False
    for i, line in enumerate(lines):
        instr = False
        for j, char in enumerate(line):
            if char == '"':
                instr = not instr
                continue
            if instr:
                continue
            if not started and char == "[" and '"packageRules"' in line[:j]:
                started = True
            if started:
                if char == "[":
                    depth += 1
                elif char == "]":
                    depth -= 1
                    if depth == 0:
                        return i
    return None


def remove_branch_scoped_rule(lines: list[str], branch: str) -> list[str] | None:
    """Remove a packageRules entry whose matchBaseBranches is exactly [branch]."""
    target = f'"{branch}"'
    for i, line in enumerate(lines):
        if line.strip() != '"matchBaseBranches": [':
            continue
        j = i + 1
        values: list[str] = []
        while j < len(lines) and lines[j].strip() not in ("]", "],"):
            values.append(lines[j].strip().rstrip(","))
            j += 1
        if j >= len(lines) or values != [target]:
            continue
        start = i
        while start >= 0 and lines[start].strip() != "{":
            start -= 1
        if start < 0:
            return None
        end = j
        while end < len(lines) and lines[end].strip() not in ("}", "},"):
            end += 1
        if end >= len(lines):
            return None
        nxt = end + 1
        while nxt < len(lines) and not lines[nxt].strip():
            nxt += 1
        is_last = nxt < len(lines) and lines[nxt].strip() in ("]", "],")
        new_lines = lines[:start] + lines[end + 1:]
        if is_last:
            k = start - 1
            while k >= 0 and not new_lines[k].strip():
                k -= 1
            if k >= 0 and new_lines[k].rstrip().endswith(","):
                new_lines[k] = new_lines[k].rstrip()[:-1] + "\n"
        return new_lines
    return None


def edit_renovate(root: Path, branch: str, write: bool) -> bool:
    text = (root / RENOVATE_FILE).read_text()
    marker = f"{branch} is end-of-life: no dependency updates"
    if marker in text:
        log(f"renovate already disables {branch}")
        return False
    lines = text.splitlines(keepends=True)
    trimmed = remove_branch_scoped_rule(lines, branch)
    if trimmed is not None:
        lines = trimmed
        log(f"removing the renovate rule scoped to {branch}; the full disable supersedes it")
    endline = find_package_rules_end(lines)
    if endline is None or endline < 1:
        die(f"could not insert packageRules entry in {RENOVATE_FILE}")
    if not re.match(r"^[ \t]*\}[ \t\r\n]*$", lines[endline - 1]):
        die(f"could not insert packageRules entry in {RENOVATE_FILE}")
    indent_line = lines[endline - 1]
    indent = " " * (len(indent_line) - len(indent_line.lstrip()))
    rule = [
        f"{indent}{{\n",
        f'{indent}  "description": "{branch} is end-of-life: no dependency updates",\n',
        f'{indent}  "matchBaseBranches": ["{branch}"],\n',
        f'{indent}  "enabled": false\n',
        f"{indent}}}\n",
    ]
    new_lines = (
        lines[: endline - 1]
        + [lines[endline - 1].rstrip("\n") + ",\n"]
        + rule
        + lines[endline:]
    )
    new_text = "".join(new_lines)
    try:
        json.loads(new_text)
    except json.JSONDecodeError:
        die(f"{RENOVATE_FILE} would be invalid JSON")
    return apply_edit(root, RENOVATE_FILE, new_text, write)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description=(
            "End of life one rhdh-must-gather release branch. Prints one "
            "JSON object. Does not commit or push."
        )
    )
    parser.add_argument("--root", required=True, help="rhdh-must-gather repository root")
    parser.add_argument(
        "--branch",
        required=True,
        help="EOL branch, e.g. release-1.10, 1.10, or 1.10.5",
    )
    parser.add_argument(
        "--remote",
        default="origin",
        help="remote to validate against (default: origin)",
    )
    parser.add_argument(
        "--write",
        action="store_true",
        help="apply the edits (default: dry-run, prints a diff)",
    )
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    root = Path(args.root).expanduser().resolve()
    if not (root / ".github").is_dir():
        die(f"not a repository root: {root}")

    branch = normalize_branch(args.branch)
    validate_branch(root, branch, args.remote)
    log(f"eol={branch}")

    files: list[str] = []
    if edit_nightly(root, branch, args.write):
        files.append(NIGHTLY_FILE)
    if edit_renovate(root, branch, args.write):
        files.append(RENOVATE_FILE)

    changed = bool(files)
    if not changed:
        log("nothing to do")
    elif not args.write:
        log("dry-run: no files written (use --write to apply)")

    payload = {
        "eol_branch": branch,
        "changed": changed,
        "remote": args.remote,
        "write": args.write,
        "root": str(root),
        "files": files,
    }
    json.dump(payload, sys.stdout, indent=2, sort_keys=True)
    sys.stdout.write("\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
