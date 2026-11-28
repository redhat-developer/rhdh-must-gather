# AGENTS.md

This file records only what you cannot work out from the code: intent behind
deliberate choices, and conventions that live outside the repository. Anything
visible in the scripts, the workflows, or the existing docs belongs there — extend
the file that owns it instead of adding it here.

`README.md`, `CONTRIBUTING.md`, `docs/`, and the `Makefile` are authoritative for
what the tool does, how it is run and tested, and what it collects.

## Intent that the code cannot express

- **A collector failure must not abort the run.** The value of a must-gather is
  the union of everything collected, so a `gather_*` script that fails should
  keep whatever partial data it already wrote, log the failure, and return so
  `must_gather` can run the remaining collectors. Only an interrupt may stop the
  run early: exit codes 130 and 143 are propagated on purpose so the EXIT trap
  still sanitizes.
- **Sanitization is a boundary, not a step.** The EXIT trap runs `sanitize` on
  every exit path. Do not add a code path that writes raw cluster data around it,
  do not skip it on error paths, and only collect secrets when
  `RHDH_WITH_SECRETS` is set.
- **All cluster commands go through `safe_exec`.** A bare `kubectl` or `helm`
  call appears to work, but skips the timeout, the interrupt polling that lets
  Ctrl-C reach the EXIT trap, and the failure details written next to the output
  file. Treat direct invocation as a bug.
- **Collection runs sequentially on purpose.** Keeping the load on the API server
  predictable and the output ordering stable matters more than speed. Do not
  parallelize collectors without discussing it first.

## Script portability

`hack/` scripts run on both Linux and macOS, so GNU-only constructs are out:

- No Bash 4+ features such as associative arrays (`declare -A`); use `case`.
- Use `sed -i.bak '...' file && rm -f file.bak` instead of `sed -i` (GNU and BSD
  disagree on the in-place flag).
- Use `cp -pPR` instead of `cp -a`.

## CI behaviour that is not written down

- A `pull_request` workflow must not use `on.pull_request.paths`. When the filter
  does not match, the workflow never runs, required status checks stay pending,
  and the pull request is blocked. Trigger on every pull request and gate steps
  with `tj-actions/changed-files` instead.

## Pull requests

- Every pull request follows `.github/PULL_REQUEST_TEMPLATE.md`: fill in the
  description, the linked Jira issue, if any, the acceptance-criteria checkboxes,
  and the reviewer test notes rather than deleting those sections.

## Changes that affect packaging

- Run `make regen-rpm-lockfile` whenever a change could alter the RPM set
  (`rpms.in.yaml`, a Containerfile, a base image bump), and commit the
  regenerated `rpms.lock.yaml`.
- Regeneration needs VPN access to the Red Hat internal network, because the
  RPM repositories it resolves against are internal. It therefore cannot run in
  GitHub Actions: regenerate locally and commit the result. This constraint is
  specific to this branch; the Go rewrite on `release-2.1` and `main` removed it.
- Vendored dependencies (`websocat`) live under `vendor/` as Git subtrees and are
  built from source because the downstream build is hermetic and cannot download
  binaries.

## Conventions

- **Issues are tracked in Jira in the `RHDHBUGS` project**, with component
  `Mustgather` — not in GitHub issues. The team reviews them there.
- **Commits follow Conventional Commits.** The body is required and explains why
  the change was made. Include an `Assisted-by:` trailer naming the AI tool used
  for agent-assisted work.
