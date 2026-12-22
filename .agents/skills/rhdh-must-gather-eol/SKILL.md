---
name: rhdh-must-gather-eol
description: >-
  Marks a Red Hat Developer Hub must-gather release branch end-of-life in
  redhat-developer/rhdh-must-gather: removes the branch from every
  hardcoded nightly matrix, deletes the conditionals and comments that
  special-case the branch, replaces the branch-scoped Renovate rule with
  a full disable, and opens a pull request against main. Use for "EOL
  release-1.10 in rhdh-must-gather", "end of life release-1.10",
  "RHIDP-9776", or dropping a release-* line from the must-gather nightly
  matrices. Nightly matrices and Renovate only.
compatibility: "This rhdh-must-gather repository; Python 3.9+; git; gh authenticated as the user who will push workflow YAML."
---

# RHDH must-gather release-branch EOL

Drop one `release-*` branch from `redhat-developer/rhdh-must-gather`
nightly CI and Renovate by running this repository's
`.agents/skills/rhdh-must-gather-eol/scripts/eol_must_gather.py`, then
opening a pull request as the signed-in user. GitHub allows that identity
to edit `.github/workflows`; a GitHub App or bot PAT without the
Workflows permission cannot.

This skill does not fire on a tag push. A maintainer invokes it with the
EOL branch (`release-1.10`, `1.10`, or `1.10.5` — all name the same
branch). It makes no assumption about release cadence or how many streams
are supported in parallel; it ends the life of exactly the branch it is
given, after checking that the branch exists on the canonical remote and
that the stream has shipped at least one `x.y.*` release tag.

## Route

Load `workflows/eol-release.md` and follow it end to end. Execute
`scripts/eol_must_gather.py` from `.agents/skills/rhdh-must-gather-eol`
in this repository. That script normalizes the branch name, validates it
against the canonical remote, and edits the nightly workflow and the
Renovate configuration; it never commits, pushes, or opens a pull
request.

## Boundaries

- A Renovate rule scoped exactly to the EOL branch is removed as part of
  its EOL, because the appended end-of-life rule disables all updates for
  the branch; rules scoped to other branches and pattern rules are never
  touched.
- Do not mint a GitHub App token, and do not set `GH_TOKEN` or
  `GITHUB_TOKEN` to `RHDH_BOT_TOKEN` or an App installation token. Do not
  add `lgtm` or `approved` labels.

## Write boundary

Dry-run, the local review branch, and `--write` file edits stay in the
user's checkout. The user's request to EOL a named branch authorizes the
local edits and the publication: commit, then push the topic branch and
open the pull request with `git` and `gh` without a separate approval
gate. The pull request always needs a human review before merge, and this
skill never adds `lgtm` or `approved` labels. The pull request body fills
the repository's `.github/PULL_REQUEST_TEMPLATE.md` directly and describes
why the branch is retired, not the file-by-file changes; do not invoke a
prose editor.

## Completion

Name the EOL branch, every path `eol_must_gather.py` updated or removed
(or that nothing changed), which dead `release-*` references the cleanup
found and what became of them, the local branch and commit, the
pull-request URL from `gh pr create`, and the outcome or skipped state of
every publication operation.
Report explicitly when nothing was pushed. The branch itself is not deleted.
