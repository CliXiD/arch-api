# arch-api

The Architecture E2E API: a Go REST service (gin + Huma v2) that will hold the typed graph of
applications, infrastructure and network paths, answer impact queries, import and export YAML, and
keep the audit log. It owns the database schema.

The walking skeleton gave it configuration, health and readiness, Prometheus metrics, JSON request
logs, optional OpenTelemetry tracing, Keycloak token validation with default-deny roles, and
`GET /api/v1/me`. The model slice adds the typed graph: tables for node and edge types, teams,
environments, nodes and edges, the built-in vocabulary and the `dev`, `uat` and `prod`
environments (seeded by migration), read-only endpoints for viewers, and a sample graph for local
development (`seed --sample`). The write slice adds create, update and delete for nodes and edges
(editors, scoped to their teams, with optimistic locking) and for teams and environments (admins,
who can also swap the sort of two environments atomically), attribute and secret checks, the append-only `change_log` written in the same transaction as every
change, a node's history, and the split between the owner role (migrations) and the runtime role
`arch_app` (the server). The impact slice adds `GET /api/v1/impact/{environment}/{id}`: what a
change to one node could affect upstream and what it depends on downstream. The neighbourhood
slice adds `GET /api/v1/nodes/{environment}/{id}/neighbourhood`: a node and everything within 1 to
3 hops of it, for the node page's focus graph. The network paths slice fills its `paths`: for each
of the node's outgoing `calls` edges, the shortest `routes_via` chain through network nodes to the
target or to a network element the target routes via. The change request slice adds
`/api/v1/change-requests`: drafts, submit with a frozen impact snapshot, withdraw and cancel. The
approvals slice adds the decisions of the CAB and of the impacted teams, with conditions, and the
`awaiting=me` list. The YAML slice adds the team file format: its JSON Schema at
`GET /schema/arch.json`, the validation package the import and the arch CLI share,
`POST /api/v1/import`, which upserts a stream of team files in one transaction (see Import), and
`GET /api/v1/export`, which writes an environment back as team files the import reads unchanged
(see Export).

## Prerequisites

- Go 1.27. `go.mod` pins the toolchain (`toolchain go1.27.2`); with `GOTOOLCHAIN=auto` (the
  default) an older `go` downloads it.
- The hub's local dev stack (Postgres 16, Keycloak with realm `arch`): see the hub's `AGENTS.md`,
  *Local services*.

## Run it

From the hub:

```bash
dev/bin/stack up                  # Postgres and Keycloak
dev/bin/apply-env arch-api        # writes repos/arch-api/.env with dummy values
```

Then in this repo, with the `.env` variables exported (`set -a; . ./.env; set +a`):

```bash
go run ./cmd/arch-api migrate up      # apply migrations as the owner (MIGRATE_DATABASE_URL)
go run ./cmd/arch-api migrate status  # applied and pending versions
go run ./cmd/arch-api seed --sample   # optional: sample graph (7 nodes, 7 edges) in prod (DATABASE_URL)
go run ./cmd/arch-api serve           # API on HTTP_ADDR, metrics on METRICS_ADDR (DATABASE_URL)
go run ./cmd/arch-api teams add platform --name "Platform"  # create a team if missing (MIGRATE_DATABASE_URL)
```

`teams add` creates the first teams of a fresh database without an admin login. It is idempotent:
an existing team prints `team <id> already exists` and exits `0` (its name is left as it is). An
invalid id or an empty name exits `1` and writes nothing. The team and its `change_log` row (actor
`system` / `arch-api teams add`, kind `service`, source `api`) are written in one transaction.
Team ids must match the Keycloak group names (`SPEC-identity-access-05`). The team API stays
admin-only.

`seed --sample` is for local development. It writes the teams `platform` and `core` and the sample
graph in one transaction, and refuses (exit `1`, nothing written) once the database has any node.

## Database roles

Two PostgreSQL roles (`adr/0014`):

- **Owner** (`arch` locally): owns the schema and runs `migrate` and `teams add` through
  `MIGRATE_DATABASE_URL` (falls back to `DATABASE_URL` when unset).
- **Runtime** `arch_app`: `serve` and `seed` connect as it through `DATABASE_URL`. Migration
  `00005_app_role_grants.sql` grants it `SELECT, INSERT, UPDATE, DELETE` on the model tables, only
  `SELECT, INSERT` on `change_log` (so the server can never rewrite history), the `change_log` id
  sequence, and `SELECT` on `goose_db_version` for `/readyz`. Migration
  `00009_change_requests.sql` grants it `SELECT, INSERT, UPDATE` on `change_requests`,
  `SELECT, INSERT, DELETE` on `cr_targets`, only `SELECT, INSERT` on `cr_impact_snapshots` (a
  snapshot is never changed), and the two id sequences. Migration `00010_cr_approvals.sql` grants it
  `SELECT, INSERT, UPDATE, DELETE` on `cr_required_approvals` and `cr_decisions` (withdraw clears
  them, a changed team decision replaces its row). Migration `00011_change_log_at_index.sql` only
  adds the index `change_log_at_idx` for the global audit order; it changes no grant. It builds the
  index `CONCURRENTLY` outside a transaction (`-- +goose NO TRANSACTION`), so writes to `change_log`
  continue meanwhile. If that build fails it leaves an invalid index: drop it
  (`DROP INDEX CONCURRENTLY change_log_at_idx`) before running `migrate up` again.

The role `arch_app` must exist before `migrate up` (the hub's dev stack creates it; in other
environments the deploy does); otherwise the migration fails with `role "arch_app" does not
exist`. A server still connecting as the owner keeps working. Every future migration that adds a
table must grant it to `arch_app` in the same migration.

`serve` starts while the database is down (`/healthz` answers, `/readyz` reports it) and stops
on SIGINT/SIGTERM. Any other command prints the usage and exits `2`.

## Configuration

Read once from the environment at start-up. A missing or invalid variable stops the process with
`config: <NAME> is required` (or `is invalid`) and exit `1`; values are never printed.
`.env.example` lists every variable with dummy values.

| var | required | default | used by |
|---|---|---|---|
| `DATABASE_URL` | yes | — | `serve`, `seed` (as the runtime role `arch_app`); `migrate` and `teams add` when `MIGRATE_DATABASE_URL` is unset |
| `MIGRATE_DATABASE_URL` | no | `DATABASE_URL` | `migrate`, `teams add` (as the schema owner) |
| `HTTP_ADDR` | no | `:8080` | `serve` |
| `METRICS_ADDR` | no | `:9090` | `serve` |
| `OIDC_ISSUER` | yes for `serve` | — | token `iss` check, discovery |
| `OIDC_AUDIENCE` | yes for `serve` | — | token `aud` check |
| `OIDC_JWKS_URL` | no | `jwks_uri` from `<OIDC_ISSUER>/.well-known/openid-configuration` | token signatures |
| `LOG_LEVEL` | no | `info` (`debug`, `info`, `warn`, `error`) | logging |
| `CORS_ORIGINS` | no | empty (no CORS headers) | `serve` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | no | unset = tracing off | tracing |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | no | `grpc` (`grpc` or `http/protobuf`) | tracing |

## Container image

`Dockerfile` builds a static binary (`golang:1.27-alpine`, `CGO_ENABLED=0`) into distroless
static (`gcr.io/distroless/static-debian12:nonroot`): no shell, only the binary at `/arch-api`.
Migrations and the YAML schema are embedded, so the image needs no other files.

```bash
docker build -t arch-api .
docker run --rm -p 8080:8080 -p 9090:9090 \
  -e DATABASE_URL=... -e OIDC_ISSUER=... -e OIDC_AUDIENCE=... arch-api
docker run --rm -e MIGRATE_DATABASE_URL=... arch-api migrate up
```

- The entrypoint is the binary and the default command is `serve`; any other arguments
  (`migrate up`, `migrate status`, ...) go straight to it.
- It runs as the distroless `nonroot` user (uid/gid 65532).
- Ports: `8080` (API, `HTTP_ADDR`) and `9090` (metrics, `METRICS_ADDR`). Liveness is
  `GET /healthz`, readiness `GET /readyz`; the image has no `HEALTHCHECK` (the chart's probes
  check them).
- Environment variables: the *Configuration* table above, nothing else. No value is baked in.

`.github/workflows/image.yml` builds it on every pull request without pushing, and pushes to
`ghcr.io/clixid/arch-api`:

| event | tag |
|---|---|
| pull request | none (build only) |
| push to `main` | `:<full 40-char git SHA>` |
| push of tag `v1.2.3` | `:1.2.3` |

There is no `latest` tag.

## Endpoints

| method | path | auth | response |
|---|---|---|---|
| GET | `/healthz` | public | `200 {"status":"ok"}` |
| GET | `/readyz` | public | `200 {"status":"ok"}`, or `503 {"status":"unavailable","failing":["database"]}` / `["migrations"]` |
| GET | `/api/v1/me` | bearer, role `viewer` | `200` subject, name, email, roles (`viewer`, `editor`, `admin`, then `cab`), teams, actor_kind |
| GET | `/api/v1/types` | bearer, role `viewer` | `200 {node_types, edge_types}`, each ordered by id |
| GET | `/api/v1/teams` | bearer, role `viewer` | `200 {items}`, ordered by id; each team carries `node_count`, the nodes it owns across all environments |
| GET | `/api/v1/environments` | bearer, role `viewer` | `200 {items}`, ordered by sort |
| GET | `/api/v1/nodes` | bearer, role `viewer` | `200 {items, next_cursor}`; filters `environment`, `kind`, `type`, `owner`, `q`; `limit`, `cursor` |
| GET | `/api/v1/nodes/{environment}/{id}` | bearer, role `viewer` | `200` node with `ETag: "<version>"`, or `404` |
| GET | `/api/v1/edges` | bearer, role `viewer` | `200 {items, next_cursor}`; filters `environment`, `type`, `from`, `to`; `limit`, `cursor` |
| GET | `/api/v1/graph?environment=` | bearer, role `viewer` | `200 {environment, nodes, edges}`, compact; gzip when accepted |
| POST | `/api/v1/nodes` | bearer, role `editor`, owner team | `201` node, `ETag: "1"`; `409`, `422` |
| PATCH | `/api/v1/nodes/{environment}/{id}` | bearer, role `editor`, owner team, `If-Match` | `200` node with the new `ETag`; `404`, `412`, `422`, `428` |
| DELETE | `/api/v1/nodes/{environment}/{id}` | bearer, role `editor`, owner team, `If-Match` | `204`, with every edge from or to the node; `404`, `412`, `428` |
| POST | `/api/v1/edges` | bearer, role `editor`, team of the `from` node | `201` edge, `ETag: "1"`; `409`, `422` |
| PATCH | `/api/v1/edges/{uid}` | bearer, role `editor`, team of the `from` node, `If-Match` | `200` edge with the new `ETag`; `404`, `412`, `422`, `428` |
| DELETE | `/api/v1/edges/{uid}` | bearer, role `editor`, team of the `from` node, `If-Match` | `204`; `404`, `412`, `428` |
| POST | `/api/v1/teams` | bearer, role `admin` | `201` team, the same shape as in the list (`node_count` 0); `409`, `422` |
| PATCH | `/api/v1/teams/{id}` | bearer, role `admin` | `200` team, the same shape as in the list (current `node_count`); `404` |
| DELETE | `/api/v1/teams/{id}` | bearer, role `admin` | `204`; `409 /problems/in-use` while it owns nodes |
| POST | `/api/v1/environments` | bearer, role `admin` | `201` environment; `409` (id or `sort` taken), `422` |
| PATCH | `/api/v1/environments/{id}` | bearer, role `admin` | `200` environment; `404`, `409` |
| DELETE | `/api/v1/environments/{id}` | bearer, role `admin` | `204`; `409 /problems/in-use` while it holds nodes |
| POST | `/api/v1/environments/{id}/swap` | bearer, role `admin` | `200 {items}`: body `{with}`; both environments with their `sort` swapped in one transaction (one change_log `update` each), ordered by the new sort; `404`, `422` (`with` is `{id}`) |
| POST | `/api/v1/admin/types/node-types` | bearer, role `admin` | `201` node type (`builtin: false`); `409`, `422` |
| PATCH | `/api/v1/admin/types/node-types/{id}` | bearer, role `admin` | `200` node type; `404`, `409` (built-in loses an attribute, or existing nodes would fail, with `count`), `422` |
| DELETE | `/api/v1/admin/types/node-types/{id}` | bearer, role `admin` | `204`; `404`, `409` (built-in), `409 /problems/in-use` while nodes use it |
| POST | `/api/v1/admin/types/edge-types` | bearer, role `admin` | `201` edge type (`builtin: false`); `409`, `422` |
| PATCH | `/api/v1/admin/types/edge-types/{id}` | bearer, role `admin` | `200` edge type; `404`, `409` (built-in loses an attribute, or existing edges would fail, with `count`), `422` |
| DELETE | `/api/v1/admin/types/edge-types/{id}` | bearer, role `admin` | `204`; `404`, `409` (built-in), `409 /problems/in-use` while edges use it |
| GET | `/api/v1/impact/{environment}/{id}` | bearer, role `viewer` | `200 {root, upstream, downstream, edges, by_team}`; `direction`, `max_depth`, `edge_types`; `404`, `422` (see Impact) |
| GET | `/api/v1/nodes/{environment}/{id}/neighbourhood` | bearer, role `viewer` | `200 {node, nodes, edges, paths}`; `depth` `1` to `3` (default `1`); `404`, `422` (see Neighbourhood) |
| GET | `/api/v1/history` | bearer, role `viewer` | `200 {items, next_cursor}`: every change_log row matching the optional filters `entity`, `actor`, `source`, `from`, `to`, newest first; `limit` (default `50`), `cursor`; `422` (see History) |
| GET | `/api/v1/history?entity=node&environment=&id=` | bearer, role `viewer` | `200 {items, next_cursor}`: the node's and its edges' change_log rows, newest first; `actor`, `source`, `from`, `to` also apply; `limit` (default `50`), `cursor`; `422` (see History) |
| POST | `/api/v1/change-requests` | bearer, role `editor`, team of a target | `201` draft CR, `ETag: "1"`, `snapshot: null`; `422` (see Change requests) |
| GET | `/api/v1/change-requests` | bearer, role `viewer` | `200 {items, next_cursor}`, newest `planned_start` first; filters `status`, `environment`, `team`, `awaiting=me`; `limit`, `cursor` |
| GET | `/api/v1/change-requests/{id}` | bearer, role `viewer` | `200` CR with its latest `snapshot`, `ETag: "<version>"`; `404` |
| PATCH | `/api/v1/change-requests/{id}` | bearer, role `editor`, requester or team of a target, `If-Match` | `200` draft CR with the new `ETag`; `404`, `409`, `412`, `422`, `428` |
| POST | `/api/v1/change-requests/{id}/transitions` | bearer, role `viewer`; the service checks the rights: an editor who is the requester, of a target's team or an admin, or `cab` to close (see Outcomes), `If-Match` | `200` CR with the new `ETag`; `{to: submitted \| draft \| cancelled \| implemented \| failed \| closed, acknowledged_conditions?, note?}`; `404`, `403`, `409`, `412`, `422`, `428` |
| POST | `/api/v1/change-requests/{id}/decisions` | bearer, role `viewer`; `cab` for the CAB, editor of the team for a team (see Approvals) | `201` CR with its `ETag`; `{as, team?, decision, conditions?, reason?}`; `404`, `403`, `409 /problems/decision-closed`, `422` |
| GET | `/schema/arch.json` | bearer, role `viewer` | `200 application/schema+json`: the JSON Schema of a team YAML document (see YAML format) |
| POST | `/api/v1/import?dry_run=` | bearer, role `editor`, member of each document's `owner` | `200 {created, updated, unchanged, deleted}`; body `application/yaml`, at most 5 MB; `422 /problems/validation` with every failure (see Import) |
| GET | `/api/v1/export?environment=&owner=` | bearer, role `viewer` | `200 application/yaml`: a stream of team documents; `422 /problems/validation` (see Export) |
| GET | `/metrics` | public, on `METRICS_ADDR` only | Prometheus text |

Every authenticated route (all but `/healthz` and `/readyz`) answers, as RFC 9457
`application/problem+json`:

- `401` (`/problems/unauthenticated`) without a valid token;
- `403` (`/problems/forbidden`) when the role is too low;
- `503` (`/problems/auth-unavailable`, `Retry-After: 5`) when a bearer token arrives while the API
  has never loaded the realm's signing keys (the fetch failed, or is held back for 5 s after a
  failure);
- `413` (`/problems/too-large`) when the request body is over 5 MB on `POST /api/v1/import` and
  over 1 MB on every other route of the API server. The limit is chosen by method and route
  template and checked before authentication; a chunked body is read into memory up to the limit.

Every operation is registered with a minimum role; a unit test fails when one is missing.

A token is a service account (`actor_kind: "service"`, subject and name = its client id) only when
its `client_id` claim equals `azp`; every other token is a user. CI clients therefore need the
`client_id` protocol mapper (user session note `clientId`) in Keycloak.

Both servers use a 10 s read-header timeout, 30 s read and write timeouts and a 120 s idle timeout.

### Metrics

`GET /metrics` on `METRICS_ADDR` (never on the API port) serves:

- `http_requests_total{method,route,status}` and `http_request_duration_seconds{method,route,status}`,
  by route template;
- the `db_pool_*` gauges (`acquired`, `idle`, `total`, `max` connections);
- the Go and process metrics;
- `arch_impact_query_duration_seconds{direction,outcome}`, a histogram with one observation per
  impact computation: one per `GET /api/v1/impact/...` that reaches the traversal, and one per
  target when a change request is submitted. It times the computation only, not the transaction or
  the rest of the request. `direction` is `up`, `down` or `both`; `outcome` is `error` when the
  computation failed (unknown environment, node or edge type, database error, cancellation) and
  `ok` otherwise. Buckets: 0.05, 0.1, 0.25, 0.5, 1, 2, 5 and 10 s ([NFR-005]: target 500 ms, limit
  2 s). No label carries model data ([NFR-001]).
- `arch_imports_total{outcome,dry_run}`, a counter with one increment per `POST /api/v1/import`
  that reaches the handler (a `prune` parameter, a missing role or a body over 5 MB does not).
  `outcome` is `ok`, `invalid` (the `422` with the stream's failures) or `error` (any other
  failure); `dry_run` is `true` or `false`.
- `arch_import_duration_seconds{outcome,dry_run}`, a histogram of the same imports timing the parse
  and the transaction. Buckets: 0.1, 0.25, 0.5, 1, 2, 5, 10 and 30 s.

### Writes

Every successful write runs in one transaction that also appends one `change_log` row per changed
entity: who (`actor` = token subject, `actor_name` = username, `actor_kind` `user` or `service`;
a service account is its client id), `source` (`ui` for a user token, `api` for a service
account, `yaml` for any token's import; the node or edge written gets the same `source`), `entity` (`node`, `edge`, `team`,
`environment`, `type`, `change_request`), `entity_key` (`<environment>/<id>`, the edge uid,
`node/<id>` or `edge/<id>` for a node or edge type, the change request's decimal id, or the id),
`action` and the
entity's JSON `before` and `after`. A rejected write leaves no row. A trigger rejects `UPDATE`,
`DELETE` and `TRUNCATE` on `change_log` for every role, the owner included.

- **Optimistic locking.** Node and edge `GET`, `POST` and `PATCH` return `ETag: "<version>"`.
  `PATCH` and `DELETE` of a node or an edge need `If-Match` with that value: without it `428`
  (`/problems/precondition-required`); with any other value, `*` or a weak tag included, `412`
  (`/problems/stale`). A `PATCH` that changes nothing returns `200` with the same version and
  writes no row.
- **Permissions.** Admins may write anything. An editor writes a node only when its `owner` is one
  of the token's `teams` (an owner change needs both the old and the new team), and an edge only
  when it may write its `from` node. Otherwise `403` (`/problems/forbidden`), `detail`
  `node is owned by team <team>`. Deleting a node deletes every edge from or to it, whoever owns
  the other end. Teams, environments and types are admin-only. An `owner` that is not an existing
  team gives `422` at `body.owner` (`team does not exist`) before any team-membership check.
- **Patches.** Each field present replaces the stored value; `tags` and `attributes` are replaced
  whole. `id`, `type`, `environment`, `from` and `to` cannot change: `422` at `body.<field>`.
- **Attributes** are checked against the type's `attributes_schema` (`type`, `enum`, `minimum`,
  `maximum`, `required`, `additionalProperties: false`). Undeclared attributes are allowed, but
  every value must be a string, number, boolean or array of strings. Edges also need both nodes in
  their `environment` and a (from kind, to kind) pair their type allows: `422` at `body.from` when
  the source node's kind starts no allowed pair of the type, otherwise at `body.to`.
- **Secrets.** Attribute names holding `password`, `passwd`, `secret`, `api_key`, `private_key` or
  `credential` anywhere, or `token` as a whole word or the end of one (`access_token`, `apiToken`;
  not `max_tokens`), and string values holding a URL with a password (whatever characters the
  password holds), a PEM header or an AWS access key id, give `422` (`/problems/secret-detected`)
  with one `errors[]` entry per attribute (`body.attributes.<name>`, `message`
  `looks like a secret`). Values are never echoed or logged.
- **Types.** A type's `attributes_schema` must use exactly the subset above: `type: "object"`,
  `properties` (may be `{}`), `required` (declared names, each once) and `additionalProperties`
  (boolean); per property a `type` of `string`, `number`, `boolean` or `array`, with `enum`
  (string or number, non-empty), `minimum`/`maximum` (number, minimum not above maximum) and
  `items: {"type": "string"}` (array, required). Anything else, an unknown keyword included, gives
  `422` at `body.attributes_schema`, `body.attributes_schema.properties.<name>` or
  `body.attributes_schema.required`. Property names follow the secret name rules
  (`422 /problems/secret-detected` at `body.attributes_schema.properties.<name>`). A changed schema
  or `allowed` is checked against every existing node or edge of the type: when any would fail,
  `409` (`/problems/conflict`) with `count`, the number of failing nodes or edges. `id` and `kind`
  cannot change. Built-in types can be renamed and gain attributes, but can't lose one or be
  deleted. A type change waits for node and edge writes of that type, and the reverse.
- **Well-known attributes** (`specs/002_model.md`, SPEC-model-11). `lifecycle` and `criticality`
  are optional and have fixed values. Migration `00008_well_known_attributes.sql` declares both on
  every built-in `application` and `infrastructure` node type. A node or edge type (create or
  patch) that declares either name must declare exactly
  `{"type": "string", "enum": ["planned", "active", "deprecated", "retired"]}` (`lifecycle`) or
  `{"type": "string", "enum": ["critical", "high", "medium", "low"]}` (`criticality`): those two
  keys, the four values each once, in any order. Anything else gives `422`
  (`/problems/validation`) with one entry at `body.attributes_schema.properties.<name>`, whose
  message names the expected shape. Names are case-sensitive (`Criticality` is not well known).
  Listing them under `required` behaves as for any property. On a declaring type, a node value
  outside the list gives `422` at `body.attributes.<name>` (`is not one of the allowed values`).

| status | type | when |
|---|---|---|
| 403 | `/problems/forbidden` | role too low, or the editor lacks the node's team |
| 404 | `/problems/not-found` | the node, edge, type, team or environment in the path does not exist (`node type not found`, `edge type not found`) |
| 409 | `/problems/conflict` | duplicate node, edge (`environment, type, from, to`), node or edge type, team or environment id or `sort` |
| 409 | `/problems/conflict` | deleting a built-in type, or a built-in type losing an attribute; no `count` |
| 409 | `/problems/conflict` | a type change existing nodes or edges would fail; `count` is the number of them |
| 409 | `/problems/decision-closed` | a change request decision when the CAB has decided or the CR is not `submitted` |
| 409 | `/problems/in-use` | deleting a team that owns nodes, an environment that holds nodes, or a type nodes or edges use; `count` is the number of them |
| 412 | `/problems/stale` | `If-Match` is not the current version |
| 422 | `/problems/validation` | request schema, unknown reference, attribute schema, kind pair; one `errors[]` entry per field |
| 422 | `/problems/secret-detected` | an attribute looks like a secret |
| 428 | `/problems/precondition-required` | `If-Match` missing on a node or edge `PATCH` or `DELETE` |

Pages hold `limit` items (default `100`, history `50`; `1` to `500`) in a stable order: nodes by
`(environment, id)`, edges by `(environment, type, from, to)`, history by `(at, id)` descending.
Pass `next_cursor` back as `cursor` for the next page; it is `null` on the last one. A bad `limit`,
`cursor` or `kind`, an unknown `environment`, or a `q` over 200 characters gives `422`
(`/problems/validation`); an unknown node gives `404` (`/problems/not-found`). Problems never echo
the received values. History of an unknown node is an empty page; a deleted node keeps its rows.

### History

`GET /api/v1/history` reads the `change_log` (`SPEC-admin-06`, `SPEC-editing-history-07`), newest
first by `(at, id)`. Every parameter is optional; they combine with AND:

- `entity`: `node`, `edge`, `type`, `team`, `environment` or `change_request`.
- `environment` and `id` (the per-node form): both or neither, and only with `entity=node`. They
  return the node's rows and its edges' rows, as before; an unknown node gives an empty page.
  Without them, `entity=node` means every node change, and no parameters at all every change.
- `actor`: exact, case-sensitive match on the subject (`actor`) or the username (`actor_name`).
- `source`: `ui`, `api`, `yaml`, `discovery` or `import`.
- `from` and `to`: RFC 3339 date-times; `at >= from` (inclusive) and `at < to` (exclusive).

`422` (`/problems/validation`, fixed messages that never echo the value) when `environment` comes
without `id` (`query.id`) or `id` without `environment` (`query.environment`), when they come
without `entity=node` (`query.environment`), when `entity` or `source` is outside its list, when
`from` or `to` is not an RFC 3339 date-time, when `from` is later than `to` (`query.from`), and for
a bad `limit` or `cursor`. Migration `00011_change_log_at_index.sql` adds `change_log_at_idx`
`(at DESC, id DESC)`, built concurrently, so the global order walks an index.

### Impact

`GET /api/v1/impact/{environment}/{id}` (viewer) returns, for the node `id` in `environment`
(`specs/007_impact-analysis.md`):

- **`upstream`** (impacted): every other node that reaches it by following edges forward,
  transitively. **`downstream`** (dependencies): every other node it reaches. Each node appears
  once per list at its shortest `distance`, ordered by `(distance, id)`. The root is never listed,
  even on a cycle; a node on a cycle with it is in both lists. Nodes are in the compact form of
  `GET /graph` (`id, kind, type, name, owner, tags`) plus `lifecycle` and `criticality`, and
  `root` adds `environment`. Both members are always present: the node's well-known attribute when
  it is a string among the fixed values, otherwise `null` (missing, another string, a number, a
  boolean or an array). No other attribute and no description is returned.
- **Parameters.** `direction` `up`, `down` or `both` (default); the other list is `[]`.
  `max_depth` `1` to `10` drops farther nodes; absent is unlimited. `edge_types` is one
  comma-separated parameter (`edge_types=calls,runs_on`); absent is every edge type. `owned_by` is
  never followed: in `edge_types` it is accepted and ignored.
- **`via`** is one shortest path as edge uids, chosen deterministically: upstream it reads from the
  node to the root, downstream from the root to the node. At each step the edge to (or from) the
  neighbour one step closer to the root with the smallest `(neighbour id, edge type)` wins.
- **`edges`** are the followed edges whose two ends are both on one returned side (the root
  included), each once, ordered by `(type, from, to)`, without attributes. They hold every `via`
  uid; with no node on either side they are `[]`.
- **`by_team`** counts each owner team's nodes in `upstream` and `downstream` after the filters;
  `{}` when both lists are empty.
- **Errors.** `404` (`/problems/not-found`, `node not found`) for an unknown node or environment.
  `422` (`/problems/validation`) at `query.direction`, `query.max_depth` or `query.edge_types`
  (`unknown edge type`). Problems never echo the received values.

The traversal is one recursive CTE per direction (`internal/db/queries/impact.sql`): each level
adds the nodes not visited yet and stops at the first empty level, so it ends on cycles and runs at
most one level per node. All reads of one request share a read-only, repeatable-read transaction.
On 2,000 nodes and 10,000 edges an unlimited query takes well under the 2 s of `NFR-005`
(`TestImpactPerformance`).

### Neighbourhood

`GET /api/v1/nodes/{environment}/{id}/neighbourhood?depth=1..3` (viewer) returns the node page's
focus graph around the node `id` in `environment` (`specs/006_app-focus-view.md`):

- **`node`** is the full node, as `GET /api/v1/nodes/{environment}/{id}` returns it.
- **`nodes`** are every other node whose forward distance (following edges `from → to`) or
  backward distance (`to → from`) is at most `depth` (default `1`). Each direction is counted on
  its own, so a caller of one of the node's dependencies is not included unless it is reachable
  one way. `distance` is the smaller of the two shortest hop counts. Every edge type is followed,
  `owned_by` and `routes_via` included. Each node appears once, the root never (even on a cycle),
  ordered by `(distance, id)`, in the compact form of `GET /graph` plus `distance`, `lifecycle` and
  `criticality` (as in Impact). No other attribute and no description is returned.
- **`edges`** are the full edges, attributes included, of any type whose two ends are both among
  the node and `nodes`, each once, ordered by `(type, from, to)`; `[]` when `nodes` is empty.
- **`paths`** has one entry per outgoing `calls` edge of the node (not to itself) that has a
  network path: `edge_uid` and `via`, the ids of the `network` nodes between caller and target, in
  order, excluding both. A path is a chain of `routes_via` edges from the node through `network`
  nodes only, ending at a network node that `routes_via` the target, or at one the target itself
  `routes_via` (networks reached through the target's infrastructure do not count). The shortest
  chain wins, ties going to the lexicographically smallest id sequence. `depth` does not limit the
  search, so `via` may name nodes not in `nodes`. Entries follow the order of the `calls` edges in
  `edges`; `calls` edges without a path have none, and the routes are only read when the node has
  an outgoing `calls` edge.
- **Errors.** `422` (`/problems/validation`) at `query.depth` outside `1` to `3` or not an integer,
  and at `path.environment` (`unknown environment`), checked before the node. `404`
  (`/problems/not-found`, `node not found`) for an unknown node. Problems never echo the received
  values.

It reuses the impact traversals with every edge type in one read-only, repeatable-read
transaction, and is not counted in `arch_impact_query_duration_seconds`. On 2,000 nodes and 10,000
edges `depth=3` takes well under the 1 s of spec 006 (`TestNeighbourhoodPerformance`).

### Change requests

A change request (CR, `specs/010_change-management.md`) plans a change to one or more target nodes
of one environment: `title` (1 to 200 characters), `description`, `implementation_plan` and
`rollback_plan` (1 to 20,000 each), `environment`, `targets` (1 to 50 node ids, each once, returned
sorted), `planned_start` and `planned_end` (later than the start), and an optional free-text
`external_ref` (up to 200; `null` in a `PATCH` clears it). Its `id` is assigned by the database and
`display_id` is `CR-<id>`. `requester` and `requester_name` are the creator's token subject and
username. Targets and the environment are stored as text, without foreign keys: deleting a node
never breaks a CR, and a deleted target stays in `targets`.

- **Statuses** (`SPEC-change-management-02`): `draft → submitted → approved | rejected`,
  `approved → implemented | failed → closed`, `cancelled` from `draft`, `submitted` or `approved`,
  and withdraw from `submitted` or `rejected` back to `draft`. `POST .../transitions` accepts
  `to` `submitted` (submit), `draft` (withdraw), `cancelled` (cancel), `implemented` and `failed`
  (from `approved`) and `closed` (from `implemented` or `failed`); `approved` and `rejected` come
  only from decisions. Every other move, `draft → draft` and anything from `closed` or `cancelled`
  included, gives `409` (`/problems/invalid-transition`). Only a draft can be edited: a `PATCH` in
  any other status gives the same `409`.
- **Permissions** (`SPEC-change-management-03`). Creating needs an admin, or an editor whose
  `teams` hold the current owner of at least one target (`403`, `requires an editor of a team that
  owns a target, or an admin`). Editing and transitions need the editor role (admins have it) and
  an admin, the requester, or `teams` holding the current owner of a target that still exists
  (`403`, `requires the requester, an editor of a target's owner team, or an admin`). Closing is
  also open to a user with the `cab` role (`403`, `requires the requester, an editor of a target's
  owner team, an admin, or the cab role`). The transitions route needs only a viewer, so the
  service applies these rules; `PATCH` still needs the editor role on the route. Rights are
  checked against the CR before a patch. Service accounts follow the same rules (`source` `api`),
  but `cab` never lets one close. Every viewer reads every CR.
- **Snapshot** (`SPEC-change-management-04`). Submitting checks that every target exists (`422`
  at `body.targets[<i>]`, `target not found`, and nothing changes), then computes the impact of
  each target as `GET /impact` does by default (both directions, no depth limit, every edge type
  but `owned_by`) in the same transaction, and merges them: per side each node once at its
  shortest distance over all targets, no target on either side, ordered by `(distance, id)`.
  Entries are `{node, distance}` (no `via`). `by_team` counts both sides; `criticality_counts`
  (`critical`, `high`, `medium`, `low`, `not_set`) and `highest_criticality` (`null` when no node
  has one) cover the upstream side, retired nodes included. The snapshot is stored in
  `cr_impact_snapshots` with `taken_at`, which is also the CR's `submitted_at`. It holds no other
  attribute, no description and no edge. A resubmit adds a new row and earlier ones stay;
  `GET` returns the latest, or `snapshot: null` while `draft` (withdraw sets `submitted_at` to
  `null`).
- **Drift** (`SPEC-change-management-06`). `snapshot.model_changed_since` is computed on every read:
  `true` when the `change_log` has a `node` or `edge` row of the CR's environment later than
  `taken_at`. Writes still in flight while the submit commits may be missed.
- **Writes.** Every create, update and status change bumps `version` (the `ETag`) and appends one
  `change_log` row (`change_request`, key `<id>`, the CR without its snapshot as `before` and
  `after`) in the same transaction. A transition's `after` also carries `note` (trimmed) when one
  was given and `acknowledged_conditions` when marked `implemented` with conditions; both keys are
  left out otherwise. A `PATCH` that changes nothing returns `200` with the same version and
  writes no row.
- **Timeline** (`SPEC-change-management-10`). Every CR detail carries `timeline`, one entry
  `{status, at, by, by_name, note}` per status change, oldest first, read from the CR's own
  `change_log` rows (no table of its own): the create row is a `draft` entry, each `update` row
  that changes the status an entry for the new status. `note` is the transition's note, or the
  CAB's reason for `approved` and `rejected`, else `null`. PATCHes and team decisions add none;
  CRs created before it get their timeline from their existing rows.
- **Errors**, in this order: `404` (`change request not found`), `403`, `428` without `If-Match`
  or `412` when it is not the current version (`*`, weak or malformed included), `409`, then
  `422`. On create the `422` field checks come before the `403`, because ownership needs existing
  targets: `body.environment` (`unknown environment`), `body.targets` (`duplicate target`),
  `body.targets[<i>]` (`target not found`), `body.planned_end` (`must be after planned_start`).
  `description`, `implementation_plan`, `rollback_plan` and `external_ref` go through the secret
  value checks (a URL with a password, a PEM header, an AWS access key id): `422`
  (`/problems/secret-detected`, `fields look like secrets`) with one entry per field at
  `body.<field>`, never the value.
- **Outcomes** (`SPEC-change-management-02`, `-12`). `implemented` needs `acknowledged_conditions`
  (up to 100 ids) to list every id of the CR's `conditions` once and nothing else (absent or `[]`
  without conditions); it is ignored for every other `to`. `failed` needs a `note` (up to 2,000
  characters, trimmed; blank counts as absent), which is optional for every other `to`. Both keep
  `submitted_at`, and so does `closed`. After the `409`, `422` at `body.note` (`a note is
  required`), `body.acknowledged_conditions[<i>]` (`unknown condition`, `duplicate condition`) or
  `body.acknowledged_conditions` (`every condition must be acknowledged`); then the note goes
  through the secret value checks (`422` `/problems/secret-detected` at `body.note`). Once
  implemented, each condition of the CR detail has `acknowledged_by`, `acknowledged_by_name` and
  `acknowledged_at`, read from that transition's `change_log` row; they are `null` before.
- **Provider** (`adr/0017`). `ChangeProvider` (`internal/model/provider.go`) is where CRs are
  managed: `Name()` is stored as `provider`, and `Submitted` runs inside the submit transaction
  after the snapshot is stored, `Withdrawn` inside the withdraw transaction, `Approvals` on every
  read of a CR that is not a draft, and `Decide` inside the decision transaction. `internal`, the
  in-app provider, is the only one, with no switch; it holds every approval rule below. Every CR
  has `provider: "internal"`, `change_type: "normal"` and `external_url: null`.

The list's `team` filter matches a CR when one of its targets exists in its environment and is
owned by that team; an unknown `team` gives an empty page, an unknown `environment` `422` at
`query.environment`. Submitting 5 targets on 2,000 nodes and 10,000 edges stays well under the 2 s
of `NFR-005` (`TestChangeRequestSubmitPerformance`).

#### Approvals

`SPEC-change-management-07` to `-09`. Every CR detail (create, read, patch, transitions,
decisions) carries `required_approvals` (the CAB first, then teams by id; `[]` while draft) and
`conditions`. An entry is `{as: cab | team, team (teams only), status: pending | approve |
approve_with_conditions | reject, decided_by, decided_by_name, decided_at, conditions, reason}`,
with `null` fields while pending.

- **Required approvers.** Submit records the CAB and, once each, the owner team of every existing
  target and of every upstream node of the snapshot whose `lifecycle` is not `retired`, without
  the requester's teams. Downstream nodes add none; a retired target still counts. The requester's
  teams are the `teams` claim stored on the CR (`change_requests.requester_teams`, never
  returned): set at create, refreshed when the requester saves a `PATCH` that writes or submits,
  kept when someone else submits; CRs created before `00010` have none and exclude no team. The
  migration gave CRs already `submitted` a CAB approval only; resubmitting computes their teams.
  Withdraw deletes the approvers and decisions (and writes only its status row); cancel keeps them.
- **Who decides.** `as: team` needs the editor role and the team in `teams`; `as: cab` needs the
  `cab` realm role, which is independent of the others (`admin` does not imply it, and a token
  with only `cab` has no viewer role). An admin gets no other right. Service accounts and the
  requester never decide. `403` details: `service accounts can't decide`, `the requester can't
  decide on their own change request`, `requires the cab role`, `requires an editor of team <team>`.
- **Rules.** `conditions` (up to 20, each 1 to 1,000 characters, stored trimmed) only and at least
  one with `approve_with_conditions`; `reason` (up to 2,000) required for `reject` and for a CAB
  approval while a required team is `pending` or `reject`, optional otherwise. A team may change
  its decision (it replaces the earlier one) until the CAB decides. A team decision leaves the CR
  `submitted` and its `version` unchanged; the CAB's makes it `approved` or `rejected`, keeps
  `submitted_at` and bumps `version`, and is final. No `If-Match`: the CR row is locked.
- **Errors**, in this order: `404` (`change request not found`); `422` at `body.team` (`required
  when as is team`, `must be absent when as is cab`); `403`; `409` (`/problems/decision-closed`)
  when the CR is not `submitted`, the CAB having decided included; `422` at `body.team` (`team is
  not a required approver`), `body.conditions` (`at least one condition is required`, `only
  allowed with approve_with_conditions`), `body.conditions[<i>]` (`must not be blank`) and
  `body.reason` (`a reason is required`); then `422` (`/problems/secret-detected`) at
  `body.conditions[<i>]` or `body.reason`, never the value. A refused decision writes nothing.
- **Conditions.** Ids are `cab-<n>` and `team-<team id>-<n>`, `n` from 1 in the decision's order:
  unique in the CR and stable while the decision stands. `conditions` lists every condition of the
  current decisions with `set_by` (the decider's username), `as` and `team`.
- **change_log.** Each decision writes one `update` row: `before` and `after` are the CR plus
  `approval`, that approver's `required_approvals` entry before and after (`pending` with `null`
  fields when it had none). A CAB decision's `after` also has the new `status` and `version`.
- **`awaiting=me`** keeps the `submitted` CRs the caller did not request where the caller has `cab`
  and the CAB has not decided, or has `editor` and one of its `teams` is a required team without a
  decision. It combines with the other filters, order and paging; a service account gets an
  empty page, and any other value gives `422`.

### YAML format

A team file (`specs/004_yaml-as-code.md`) is a YAML stream of documents separated by `---`; each
describes what one team owns in one environment. `schema/arch.schema.json` (JSON Schema 2020-12,
embedded, served at `GET /schema/arch.json`) defines a document, and `schema/testdata/team.yaml`
is an example:

- **Shape.** `version: 1`, `environment` and `owner` (slugs, required), then `nodes` (`id`, `type`,
  `name`, optional `description`, `tags`, `attributes`) and `edges` (`type`, `from`, `to`, optional
  `attributes`). `owner` is set per document only. Attribute values are strings, numbers, booleans
  or arrays of strings.
- **Optional lists.** `nodes` and `edges` may be left out; a missing list is an empty one.
- **Unknown keys** at the top level and in a node or an edge are rejected; free-form values go
  under `attributes`.
- **Validation** is `internal/archyaml`: `Parse` checks YAML syntax, the schema and secrets
  offline; `Check` checks type ids, attributes against each type's schema and the kind pairs of
  edges whose two ends are in the stream, against the live types. Empty documents are skipped.
- **Errors** have the document (0-based among the non-empty documents), the path in the document
  (`nodes[3].attributes.port`, `edges[0].to`), the 1-based line in the stream and a fixed message
  (`is required`, `is not allowed`, `must be a slug matching ...`, `invalid YAML`, `looks like a
  secret`, ...), ordered by document, line and path. A message never holds a value of the input.

### Import

`POST /api/v1/import` (`specs/004_yaml-as-code.md`) takes a stream of team YAML documents as the raw
body (`Content-Type: application/yaml`, at most 5 MB) and needs the `editor` role. It is all or
nothing: every check runs before any write, and one failure fails the whole stream.

- **Success** is `200`:
  `{"created": [{"kind": "node", "key": "prod/orders-api"}], "updated": [...], "unchanged": 12, "deleted": []}`.
  A node's `key` is `<environment>/<id>`, an edge's `<environment>/<type>/<from>/<to>`. Nodes come
  before edges, each ordered by key. `unchanged` counts the nodes and edges equal to what is
  stored. `deleted` is always `[]`. A stream with no non-empty document returns empty lists.
- **Failure** is one `422 /problems/validation` (`detail` `import failed validation`) whose
  `errors` are `{document, path, line, message}`: the document's 0-based index among the
  non-empty documents, the path in it (`""` for the document itself), the 1-based line in the
  body (`0` when unknown) and fixed text, ordered by document, line, then path. Schema, type,
  reference, permission and secret failures all use it; a secret keeps `looks like a secret`.
  No message holds a value of the input, and the import logs neither the body nor attribute values.
- **Alias bombs.** Before anything is decoded, `archyaml.CheckExpansion` counts each document's
  values with every alias expanded to its anchor's value. A document whose aliases add more than
  1,000,000 values fails the whole stream with one error, `too many aliases`, at the document's
  first line. Ordinary anchors are unaffected, and a document without aliases never fails.
- **Checks.** First the offline checks of `archyaml.Parse` (YAML, schema, secrets); a document
  that fails them takes no other check, but its nodes still count as edge ends. Then, in the
  transaction, for the other documents:
  - `environment`: `unknown environment` (its items take no further checks);
  - `owner`: `team does not exist` (its items take no permission checks), or, once per document,
    `not a member of this team` when the caller is not an admin and the team is not in `teams`;
  - `nodes[i].type` / `edges[i].type`: `unknown node type` / `unknown edge type`; attributes
    against the type's schema at `nodes[i].attributes.<name>` / `edges[i].attributes.<name>`;
  - `nodes[i].type`: `cannot change` when the stored node has another type;
  - `nodes[i]`: `node is owned by a team you are not a member of` when the stored node's owner is
    another team the caller (not an admin) is not a member of: a move needs both teams;
  - `nodes[i].id`: `duplicate node in the push`, and `edges[i]`: `duplicate edge in the push`, for
    the second and later occurrence of the same `(environment, id)` or
    `(environment, type, from, to)` across all documents;
  - `edges[i].from` / `edges[i].to`: `no such node in the environment` when the end is neither a
    node of the push in the same environment nor a stored one;
  - `edges[i].from`: `source node is owned by a team you are not a member of` when the source is a
    stored node outside the push of a team the caller (not an admin) is not a member of. A source
    in the push belongs to its document's `owner`, checked there; the target may be any team's;
  - the kind pair of every edge, at `edges[i].from` or `edges[i].to`, with each end's kind taken
    from the push, or from the stored node when it is not in the push.
- **Writes.** A YAML node is the whole desired state: the document's `owner`, its `name`, and its
  `description` (missing is `""`), `tags` (missing is `[]`) and `attributes` (missing is `{}`).
  Nodes are keyed `(environment, id)` and written before edges, which are keyed
  `(environment, type, from, to)`. A new item is created with `source: yaml` and version 1; an
  item that differs is updated with `source: yaml` and version + 1; an item equal to what is
  stored writes nothing and keeps its `source`. Each created or updated item gets one
  `change_log` row with `source` `yaml` and the token's actor (a service account stays
  `actor_kind` `service`). The import never deletes.
- **Locks.** The types the push uses are share-locked; then its stored nodes are locked for update
  and the stored edge ends outside it share-locked, each in `(environment, id)` order; then its
  stored edges are locked for update.
- **Dry run.** `dry_run=true` runs the same checks and writes in the same transaction, then rolls
  back: the response is the same, and no node, edge or `change_log` row changes.
- **Prune** is not supported yet (#49): a request with a `prune` parameter, whatever its value,
  fails with `422 /problems/validation` at `query.prune` (`not supported`) and writes nothing.
- **Other statuses**: `400` for a body of zero bytes (Huma requires a body; a stream without
  documents, such as `---`, is a `200`), `401`, `403` (no `editor` role; team permissions are `422`
  entries), `413` over 5 MB, `500` on a database error.

`internal/yamlimport` runs it: it parses the stream, hands the documents to
`model.Service.Import` (`internal/model/import.go`), merges both kinds of failure with their lines
and records the metrics. On 500 nodes and 2,000 edges it takes about 1 s.

### Export

`GET /api/v1/export?environment=<env>&owner=<team>` (`specs/004_yaml-as-code.md`) returns team
YAML documents as `application/yaml` and needs the `viewer` role. `environment` is required;
`owner` is optional.

- **Documents.** Without `owner`, one document per team that owns a node in the environment,
  ordered by team id and separated by `---`. With `owner`, exactly that team's document.
- **Edges** belong to the team that owns their source node: an edge from another team's node into
  one of the team's nodes is in the other team's document, never in this one.
- **Order.** Keys come as `version, environment, owner, nodes, edges`; a node's as `id, type, name,
  description, tags, attributes`; an edge's as `type, from, to, attributes`; attribute keys sorted.
  Nodes are ordered by id and edges by `(type, from, to)`, compared byte by byte, not by the
  database collation. Tags keep their stored order. Two calls on unchanged data return the same
  bytes.
- **Left out when empty.** `description`, `tags` and `attributes`. `nodes` and `edges` are always
  written, as `[]` when empty.
- **Empty cases.** A team with no node in the environment (`owner` given) gets one document with
  `nodes: []` and `edges: []`. An environment with no nodes and no `owner` is a `200` with an
  empty body.
- **Round trip.** Every document passes `archyaml.Parse` and `schema/arch.schema.json`, and
  importing the export changes nothing: the import reports every item `unchanged`. Strings the
  YAML library would read back differently (`"true"`, `"8080"`, `".inf"`, tabs, ...) are written
  double-quoted; an attribute mapping with such a key is written on one line in flow style.
- **Size.** A whole-environment export may be larger than the import's 5 MB limit; re-import such
  an export per owner (`owner=<team>`).
- **Errors.** `422 /problems/validation` at `query.environment` (`unknown environment`, or
  required) or `query.owner` (`team does not exist`); no message holds the value sent. `401`,
  `403`, `500` on a database error. The export writes nothing and logs no value.

`internal/yamlexport` runs it: it reads the documents with `model.Service.Export`
(`internal/model/export.go`, two queries in one read-only snapshot) and encodes them with
`archyaml.Encode`.

## OpenAPI

`api/openapi.yaml` is the contract with `arch-web`. It is generated from the Huma types; never edit
it by hand.

```bash
make openapi        # regenerate api/openapi.yaml; commit it with the change
make openapi-check  # fail when the committed file is stale (writes only a temp file)
```

## Database code

Queries are SQL in `internal/db/queries/`; sqlc generates typed Go for them in `internal/db/dbq`
from those files and the schema in `migrations/`. Never edit `internal/db/dbq` by hand.

```bash
make sqlc           # go tool sqlc generate; commit the result with the query change
```

## Checks

The same steps run in CI (`.github/workflows/ci.yml`) and in the hub's factory gate
(`factory/checks/arch-api.sh`). The image workflow (`.github/workflows/image.yml`) builds the
container image next to it (see *Container image*):

```bash
go vet ./...
go tool golangci-lint run ./...
go test -count=1 ./...
go build ./...
make openapi-check
```

Integration tests run against a real PostgreSQL 16 in a container (testcontainers), so they need
podman or docker. They create the role `arch_app`, migrate as the container's owner `arch`, and
run the API as `arch_app`. They sit behind the `integration` build tag and stay out of the checks
above:

```bash
go test -tags integration -count=1 ./...
```

With podman, point testcontainers at its socket, for example
`DOCKER_HOST=unix://$(podman machine inspect --format '{{.ConnectionInfo.PodmanSocket.Path}}')`
and `TESTCONTAINERS_RYUK_DISABLED=true`.

CI runs the integration tests in `.github/workflows/integration.yml` on every pull request and
push to `main`, outside the factory gate.

## Layout

```
cmd/arch-api         subcommand dispatch: serve, migrate up|status, seed --sample, teams add
cmd/openapi          prints the OpenAPI YAML (make openapi)
internal/config      environment parsing and validation
internal/auth        JWKS cache, token validation, roles, Principal
internal/httpapi     gin engine, Huma API, middleware, routes, handlers
internal/archyaml    team YAML files: parse a stream with line numbers, validate against the schema and
                     the live types, encode documents for the export
internal/yamlimport  the YAML import: parse, check and write through the model, merge the errors with
                     their lines, record the import metrics
internal/yamlexport  the YAML export: read the documents through the model and encode them
internal/model       model reads (paging, cursors, graph, impact, neighbourhood), writes with the
                     change_log, history, attribute validation, secret detection, the sample seed,
                     and change requests with their provider
internal/health      readiness checks
internal/observability  slog, Prometheus metrics, OpenTelemetry
internal/db          pgxpool and goose
internal/db/queries  SQL queries for sqlc
internal/db/dbq      sqlc output (make sqlc); never edit by hand
migrations           goose SQL migrations, embedded; never edit an existing one
schema               JSON Schema of the team YAML format, embedded; testdata/team.yaml is a sample
Dockerfile           container image: static binary on distroless, non-root
.github/workflows    ci.yml (checks), image.yml (builds the image, pushes it to GHCR from main and v* tags)
```

## Documents

In the hub's `docs/`: specs `specs/001_identity-access.md`, `specs/002_model.md`,
`specs/003_editing-history.md`, `specs/004_yaml-as-code.md`, `specs/006_app-focus-view.md`,
`specs/007_impact-analysis.md`, `specs/008_admin.md`,
`specs/009_operations.md` and `specs/010_change-management.md`; ADRs
`adr/0003` (gin + Huma), `adr/0004` (database and migrations), `adr/0005` (change log),
`adr/0006` (architecture as code: YAML and the arch CLI), `adr/0008` (Keycloak), `adr/0009`
(hosting and deployment), `adr/0010` (CI), `adr/0011` (observability), `adr/0013` (runtime
versions), `adr/0014` (database roles) and `adr/0017` (change management behind a provider interface).
