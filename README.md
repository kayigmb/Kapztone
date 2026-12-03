# ChainTrack
Technical report [ https://drive.google.com/file/d/1vJhLzAMLBbOWfQ3nO4tFyq_0gIrbshyB/view?usp=sharing]

Video Link - [https://youtu.be/ddTPQMU7mz8]

Blockchain-backed digital product passports for transparent, tamper-evident shipments.



Every lot (coffee, cocoa, minerals, medicines, any commodity) gets a passport at a verified, licensed, geolocated origin facility. The passport follows the lot through processing, transport, export and import. Each change of hands is signed by both businesses, the rules of the commodity are enforced on every step, and the record is anchored on a blockchain. Anyone can scan the passport's QR code and check its whole history back to the origin.

## What it does

- **Passports at the origin.** A producer issues a passport from one of its own approved, licensed facilities, naming what was produced (commodity, unit, quantity). The passport is the record of what the facility produced.
- **Custody handovers signed by both sides.** The sender signs the handover (EIP-712 typed data) and the receiver accepts or rejects it after weighing the goods. A handover can carry photos, a seal number, a checklist and a location. Part of a lot can be handed over, which splits it into its own passport.
- **Transforms with mass balance.** Processing turns input passports into output passports. Outputs may never exceed inputs; the contract checks the same rule.
- **Any product.** No product has to be set up first: the producer names the commodity when issuing. Lots then move freely: any holder hands over to any verified trading business, with an optional label for the move.
- **Certificates.** Accredited certifiers and regulators attach certificates to facilities and passports. The file's hash goes on-chain; a copy can go to IPFS. Certificates can be revoked.
- **Rules and flags.** The API flags actions it allows but finds close to a limit, such as a yield of 98% or more of the maximum, or a weight near the tolerance. Anyone in the chain can raise a flag, and a regulator's admin clears or upholds it. A revoked passport revokes everything made from it.
- **Public verification.** `/p/<code>` shows the lot's journey, origins, certificates and a verdict (verified, warning, failed). The verdict comes from re-checking the database against the chain, the stored files and the mass balance.
- **Audit and reports.** Every successful change is written to a hash-chained audit log. Volume, blocked-action and verification-outcome reports export to CSV or PDF.

## Who uses it

Organisations register, upload KYB documents and are verified by the platform. Their kinds are:

- **Producer**: issues passports from its own facilities; also hands over and transforms.
- **Processor, transporter, exporter, importer**: hold and move lots (transporters do not transform or retire).
- **Every organisation** registers its own facilities (farm, depot, yard, office, lab) to show where it works; the platform approves each one.
- **Certifier**: issues certificates for the types it is accredited for, optionally naming which of its own facilities (office, lab) it was issued at. It looks another organisation's lot up by its code or QR, and finds another's certificates by search, rather than listing them all.
- **Regulator**: everything a certifier does, plus resolving the flags the platform assigns to it.
- **Platform admin** (superadmin): approves organisations and facilities, accredits issuers, assigns flags to regulators, curates facility kinds and runs reports.

Each organisation works on its own subdomain (`acme.chaintrack.app`). Inside an organisation, users have roles; an org admin invites colleagues. Sign-in supports two-factor codes, and signing an action on the chain needs a separate signing PIN.

### Who may do what

A person's permissions are their role's permissions narrowed by their organisation's kind (`effective = role ∩ kind`, `backend/internal/auth/permissions.go`: `DefaultRoles`, `KindPermissions`, `Effective`). The people who check the chain never trade in it. Route guards and `GET /me` both use the effective set, so the sidebar and buttons follow it.

**Layer 1: what each kind of organisation may do**

| Permission | producer | processor | transporter | exporter / importer | certifier | regulator |
|---|---|---|---|---|---|---|
| org:read, org:manage, document:read, user:manage | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| org:search (directory; `?receivers=true` lists trading kinds only) | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| facility:read (own facilities; one linked from a passport opens by id) | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| facility:manage (register own facilities: farms, depots, yards, offices, labs) | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| passport:issue | ✅ | | | | | |
| passport:read (certifiers and regulators open another organisation's lot by its code or QR) | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| passport:retire | ✅ | ✅ | | ✅ | | |
| handover:create, handover:accept | ✅ | ✅ | ✅ | ✅ | | |
| transform:create | ✅ | ✅ | | ✅ | | |
| certificate:issue, certificate:revoke | | | | | ✅ | ✅ |
| flag:create | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| flag:resolve (flags raised by it or assigned to its people) | | | | | | ✅ |
| audit:read, report:read | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| org:verify, audit:verify, facility:kinds, facility:suspend (approve, suspend, reinstate facilities) | platform superadmin only | | | | | |

A handover's receiver must be a trading kind: one sent to a certifier or regulator is refused. Certificates still need an on-chain accreditation for their type.

**Layer 2: what each role may do inside its organisation**

| Role | Permissions (before the kind narrows them) |
|---|---|
| org_admin | everything an organisation may hold: the table above, including user:manage, org:manage, certificate:revoke, facility:manage and flag:resolve |
| member | day-to-day work: passport:issue/read/retire, handover:create/accept, transform:create, certificate:issue, flag:create, facility:read, org:search, report:read |
| superadmin | every permission on the platform address; at an organisation's address, what that organisation's admin may do |

## Architecture

```
browser ──▶ Caddy (TLS, prod only) ──▶ Next.js web app ──/api──▶ Go API ──▶ PostgreSQL + PostGIS
                                                                    │  ├──▶ Redis (cache, rate limits)
                                                                    │  ├──▶ S3-compatible bucket (RustFS in dev)
                                                                    │  └──▶ IPFS via Pinata (optional)
                                                                    ▼
                                                     chain_outbox table
                                                                    │
                                              relayer ──────────────┴──▶ contracts (Hardhat local / Polygon Amoy)
```

- The **web app** (Next.js, App Router) passes `/api/*` through to the Go API with the browser's session cookie.
- The **API** never talks to the chain when writing. Each change is written to Postgres together with an outbox item in the same transaction.
- The **relayer** sends outbox items to the contracts one at a time, in order, and records the transaction hash.
- **Verification** reads the chain directly. While the chain is down it answers with a warning, never "verified".

## Repository layout

| Path | What is there |
| --- | --- |
| `backend/cmd/api`, `backend/cmd/relayer` | The two Go programs |
| `backend/internal/` | One package per area: `auth` (sessions, roles, 2FA, rate limits), `org`, `user`, `facility`, `passport` (issue, handovers, transforms, rules), `attestation` (certificates), `flag`, `verify`, `audit`, `notify`, `stats`, and the shared `chain`, `config`, `httpx`, `listq`, `logx`, `upload`, `cache`, `secret`, `dbx`, `mailtmpl`, `server` |
| `backend/internal/chain/bindings/` | Generated Go bindings for the contracts (see below) |
| `backend/db/migrations/` | SQL migrations |
| `backend/api/openapi.yaml` | The API contract; a test fails if a route is missing from it |
| `backend/tests/` | Go tests, including the DB suite against real Postgres and Redis |
| `frontend/` | Next.js app; `e2e/` holds Playwright specs and `__tests__/` holds unit tests |
| `contracts/` | Solidity: `OrgRegistry`, `FacilityRegistry`, `PassportRegistry`, `CustodyManager`, `AttestationRegistry` (Hardhat) |
| `infra/` | Docker Compose files (infra, dev, prod) and the production `Caddyfile` |
| `tools/sim`, `tools/baseline` | Evaluation dataset with fraud cases, and the baseline comparison |
| `docs/` | `design.md` (screens and flows), `operations.md` (settings, deployment, running it) |

## Prerequisites

- Go 1.26
- Node 22 and pnpm 10 (`corepack enable`)
- Docker with the Compose plugin
- uv, only for `make slither`

## Development

### On this machine (recommended)

1. Copy `.env.example` to `.env` and fill every value. Keep `APP_ENV=dev` and `APP_URL=http://localhost:3000`. For the chain keys use Hardhat/anvil's public test accounts #0 (admin) and #1 (relayer).
2. `make infra` starts Postgres + PostGIS, Redis and the RustFS bucket, and runs the migrations.
3. `make chain` starts the local chain (leave it running). In another terminal, `make deploy` and paste the 5 `*_ADDRESS` lines it prints into `.env`.
4. `make api`, `make relayer` and `make web`, each in its own terminal: the API on :8080, the relayer, and the web app on :3000.
5. Check `http://localhost:3000/api/healthz` answers `"mode":"dev"`.

Sign in at `http://localhost:3000` with `SUPERADMIN_EMAIL` / `SUPERADMIN_PASSWORD` from `.env`; the first superadmin is created on start-up. Organisations open at `<slug>.localhost:3000`.

Dev mode differs from prod: no rate limits or lockouts, `?pslug=<slug>` picks the acting organisation, and reset links are written to the API log. `SMTP_HOST=none` and `PINATA_JWT=none` are fine.

### In containers

`make dev` runs the database, Redis, RustFS, migrations, a local chain with the contracts deployed (on `localhost:8545`), the API (on `localhost:8080`) and the relayer in containers; run the web app beside it with `make web`. They run from small built images (the same multi-stage Dockerfiles as production); run `make dev` again after changing Go or contract code, and the cached rebuild takes seconds. `make logs` follows them, `make down` stops them.

- The containers read `.env` themselves and reach each other by name; `.env` keeps the addresses for running natively (`CHAIN_RPC_URL=http://127.0.0.1:8545`).
- The dev chain (`contracts/Dockerfile`: Foundry's anvil, contracts compiled at build time, deployed by `contracts/chain.sh`) starts empty on every start and the deploy lands on the same addresses each time (printed in the chain container's log). `make chain` / `make deploy` remain for running outside Docker or deploying to a testnet.

### Resetting

- Restarting `make chain` wipes the chain: run `make deploy` again, paste the new addresses, and clear `chain_outbox`. Or start from an empty database: `make down`, `docker volume rm chaintrack-dev_db-data`, `make infra`.
- `make storage-reset` deletes every dev upload.
- Postgres 19 cannot read a volume made by an older major version (16 and earlier also kept data in a different folder). After the upgrade, start from an empty database as above.

## Make targets

| Target | What it does |
| --- | --- |
| `make infra` | Database, migrations, Redis, RustFS (file bucket) |
| `make storage-reset` | Delete every dev upload; the API recreates the bucket on start |
| `make api` / `make web` / `make relayer` | Run each part on this machine |
| `make chain` | A local chain on http://127.0.0.1:8545 (chain id 31337) |
| `make deploy` | Deploy the contracts to the chain in `.env`; prints the address lines |
| `make bindings` | Compile the contracts and regenerate the Go bindings |
| `make dev` / `make prod` | Dev: chain (deployed), API, relayer and infra in containers, reloading on save (web via `make web`); prod: everything from built images |
| `make down` / `make prod-down` / `make logs` | Stop the containers, or follow their logs |
| `make test` | Go vet + tests, frontend lint + build + unit tests, contract tests |
| `make test-db` | Backend tests against the real Postgres and Redis, with coverage |
| `make e2e` | Playwright against the running stack |
| `make sim` | Evaluation dataset + fraud cases (`ARGS="-lots 5 -fraud 1"` for a quick run) |
| `make slither` | Static analysis of the contracts; fails on a high finding |

## Checks

- `go vet ./...` and `CGO_ENABLED=0 go test ./...` in `backend/`. For the DB suite run `make test-db`; stop the relayer first, because it shares the dev database.
- `pnpm lint`, `pnpm build`, `pnpm test` and `pnpm audit --prod` in `frontend/`.
- `pnpm test` in `contracts/`, and `make slither`.
- `make e2e` covers the happy path plus the custody side paths: reject, cancel, certificate issue and revoke, and a flag cleared by a regulator.
- Latest e2e run (2026-11-09, Chromium): **5 passed**, 0 failed, 1 skipped (the screenshot spec, which runs only with `SCREENS=1`).

  ![Playwright report: 5 passed, 0 failed, 1 skipped](docs/img/playwright-report.png)
- Screenshots: `SCREENS=1 pnpm exec playwright test e2e/screens.spec.ts` in `frontend/`, with the stack running. The images land in `frontend/screens/`.
- `make sim ARGS="-lots 5 -fraud 1"` for a quick evaluation run (see `tools/README.md`).

CI (`.github/workflows/ci.yml`) runs the Go, frontend (including the dependency audit) and contract checks on pushes to `main` and on pull requests.

## Generated code

`backend/internal/chain/bindings/*.go` is generated by `make bindings`, which compiles the contracts with Hardhat and runs go-ethereum's `abigen` on each ABI. Do not edit these files by hand: the next `make bindings` overwrites them. To change a contract, edit its `.sol` file in `contracts/contracts/`, run `make bindings`, and redeploy with `make deploy`.

## Production

### 1. Server

- A Linux server with Docker and the Compose plugin; clone the repository there.
- DNS: two A records to the server, `DOMAIN` and `*.DOMAIN`, at any DNS provider.
- Firewall: open 22, 80 and 443 only. The database and Redis bind to 127.0.0.1; the API and web app publish no port, and none must ever be opened.

### 2. Chain (Polygon Amoy)

1. Make two keys used for nothing else (`openssl rand -hex 32` each): an admin key and a relayer key.
2. Send both addresses test POL from the Amoy faucet (the admin pays for the deploy, the relayer for everything after).
3. In `.env`: `CHAIN_RPC_URL=<Amoy RPC URL>`, `CHAIN_ID=80002`, `CHAIN_ADMIN_KEY=0x<admin>`, `CHAIN_RELAYER_KEY=0x<relayer>`.
4. `make deploy` and paste the 5 printed address lines into `.env`.
5. Remove `CHAIN_ADMIN_KEY` from the server's `.env` and keep it offline; it is only needed to grant or revoke roles.

### 3. `.env`

Start from `.env.example`. The API refuses to start in prod if any of these is wrong:

| Setting | Prod value |
| --- | --- |
| `APP_ENV` | `prod` |
| `APP_URL` | `https://DOMAIN` (bare, e.g. `https://chaintrack.app`) |
| `JWT_SECRET` | at least 32 characters (`openssl rand -hex 32`) |
| `ENCRYPTION_KEY` | exactly 64 hex characters (`openssl rand -hex 32`); changing it makes stored secrets unreadable |
| `SUPERADMIN_PASSWORD` | 12 to 72 characters |
| `CHAIN_RELAYER_KEY` | not a Hardhat test key |
| `STORAGE_*` | a private managed bucket (AWS S3 or GCS, see `.env.example`); RustFS does not run in prod |
| `SMTP_USE_TLS` | `true` (unless `SMTP_HOST=none`) |

Also set `LOG_FORMAT=json` and fresh `POSTGRES_PASSWORD`. Leave `PINATA_JWT=none` unless certificates may be public: a pinned file can be read by anyone and cannot be taken back.

### 4. Deploy

`make prod` builds the images, runs the migrations and starts everything; only the web app is published, on `127.0.0.1:WEB_PORT` (default 3000). The server's own Caddy handles TLS: paste `infra/Caddyfile` into it (domain and port filled in) and reload. Check `https://DOMAIN` and `https://DOMAIN/api/healthz` (answers `"mode":"prod"`).

Caddy gets a Let's Encrypt certificate for each host on its first visit, after asking the API (`GET /tls/allowed`), so only the platform's own domain and registered organisations' subdomains get one. The first visit to a new subdomain takes a few seconds. Keep Caddy's data directory, or every restart re-issues certificates and runs into Let's Encrypt's limits.

### 5. Running it

```sh
PROD="docker compose --env-file .env -p chaintrack-prod -f infra/compose.infra.yml -f infra/compose.prod.yml"

git pull && make prod                                  # update (rebuilds, applies new migrations)
make prod-down                                         # stop
$PROD logs -f api relayer                              # logs
$PROD exec -T db pg_dump -U chaintrack chaintrack > backup.sql   # back up (use your POSTGRES_USER / POSTGRES_DB)
```

Watch `chain_outbox` for `failed` items (refused by a contract, never retried) and old `pending` ones (chain unreachable or relayer down). Queries, key rotation, lockouts and the audit log are in `docs/operations.md`.

## Security notes

- **Sessions:** the session is an HttpOnly cookie (a signed JWT with a token version, so "sign out everywhere" works). Every change must come from the site's own origin.
- **Rate limits:** sign-in is limited per address and per email, with a lockout. Codes, sign-ups and resets are limited too.
- **Two-factor sign-in and signing PIN:** 2FA has recovery codes. The signing PIN is required for every action that goes to the chain.
- **Organisation keys:** each organisation's signing key is encrypted at rest (`ENCRYPTION_KEY`).
- **Database:** every query takes values as bound parameters. List sorting is limited to an allow-list of columns.
- **Visitor addresses:** in production the API publishes no port and the web app only on 127.0.0.1. Caddy sets the real visitor address, so a visitor cannot fake their own.

See `docs/operations.md` for settings, key handling, lockouts and the audit log.
