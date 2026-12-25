---
name: verify
description: Run new-api locally against a throwaway database and use a change the way a client or user would. Use after a change and before saying it works, when passing tests alone don't show the behaviour.
---

# Verify a change in the running app

`scripts/check.sh` shows the code builds and the covered cases pass. This skill is for seeing the changed behaviour itself. Use only local, throwaway state: no production database, no real customer or provider key, and no paid upstream call unless the user authorized that test in this task.

## Start an isolated backend

From the repo root, keep all state in a temporary directory:

```sh
tmp=$(mktemp -d)
# API-only checks can use an empty UI; build web/ first when the change touches it.
[ -e web/dist/index.html ] || { mkdir -p web/dist && : >web/dist/index.html; }
GOWORK=off go build -o "$tmp/new-api" . &&
  SQLITE_PATH="$tmp/verify.db" SESSION_SECRET="$(openssl rand -hex 16)" \
    "$tmp/new-api" --port 3300 --log-dir "$tmp/logs"
```

Run the server in the background and wait until `curl -fsS http://127.0.0.1:3300/api/status` answers. The new instance is uninitialized:

- `POST /api/setup` with JSON `username` (12 characters at most), `password` and the same `confirmPassword` creates the root user. Generate the password, e.g. `openssl rand -hex 12`.
- `POST /api/user/login` with `username` and `password` returns `data.access_token`. Send it as `Authorization: Bearer <token>` on dashboard API calls; `GET /api/user/self` confirms it works.

Afterwards stop the server, delete `$tmp`, and remove `web/dist/index.html` if you created it.

## Use the change

- API: call the changed endpoints with curl, with and without a valid session or token, and check status codes, response bodies and the rows they write.
- Relay: point a channel's base URL at a small local stub that returns the upstream responses you need: errors, streams cut short, explicit `0`, `false` and empty fields. Send requests through `/v1/...` with a token from this instance.
- Billing: read `.agents/rules/billing.md` first. Compare quota, usage logs and ledger rows before and after each request, including failures and refunds.
- Databases: SQLite is the run above. For PostgreSQL and MySQL, start local containers (`docker-compose.dev.yml` has PostgreSQL and Redis) and set `SQL_DSN`; AGENTS.md lists the minimum versions.
- Web: with the backend running, `cd web && bun install --frozen-lockfile && bun run dev`. Open the changed screens in the browser, try them in at least two interface languages, and check the console for errors.

## Report

List the commands you ran and what you saw. Name anything you could not run here (no Docker, no bun, no stub for an upstream) and say it is still unverified.
