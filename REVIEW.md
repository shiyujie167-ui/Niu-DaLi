# Review guide

AGENTS.md holds the rules. This file says what matters most when reviewing a change here.

## What counts as a failure

Report as Important anything that can, on any supported database (SQLite, MySQL, PostgreSQL):

- charge the wrong amount, charge twice, skip a refund, or leave quota, usage logs and ledger out of step (see `.agents/rules/billing.md`);
- let a request through without the right auth, group or token check, or show one user's data, keys or logs to another;
- break relay traffic: an explicit `0`, `false` or empty value dropped on its way upstream, a stream cut short, an upstream error swallowed or misreported;
- lose or corrupt data in a migration, or work on one database only.

## How to report

- Give each finding a `file:line`, the input or state that triggers it, and what goes wrong. No evidence, no finding.
- Skip what CI already checks: vet, build, tests, typecheck, gofmt and the policy gates in `scripts/check.sh`. Skip generated files, lockfiles and translation files.
- At most 5 nits, after the real findings.
- On a re-review, look only at what changed since the last review.
- A `check:allow-json` or `check:allow-lock` marker exempts a line from a gate: check that the reason holds.
