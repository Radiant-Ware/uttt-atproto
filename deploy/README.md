# Deployment

Three moving parts on one VPS (Ubuntu 24.04, aarch64), with Caddy already terminating TLS for
the other sites on the box:

| what | where | port |
|---|---|---|
| Caddy | systemd | 80/443 |
| appview + indexer | `docker compose` in `~/uttt` | appview on `127.0.0.1:8090` |
| Postgres | the same compose file | `127.0.0.1:5432` |

`uttt.wickd.xyz` proxies to `127.0.0.1:8090`; everything else stays on loopback.

## Deploying a change

The image carries two binaries — the appview and the indexer are the same program with
different arguments — and the client is static files mounted at `/web`.

```sh
# from a checkout, on the development machine (the VPS is arm64)
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags '-s -w' -o appview ./cmd/appview
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags '-s -w' -o indexer ./cmd/indexer
( cd client && npm ci && npm run build )

scp appview indexer appview.wicked@…:~/uttt/appview/     # plus the Dockerfile
scp client/dist/* wicked@…:~/uttt/web/
ssh wicked@… 'cd ~/uttt && docker build -q -t uttt-appview appview && docker compose up -d'
```

`~/uttt/.env` holds `POSTGRES_PASSWORD` and `DATABASE_URL`, mode 600, and is the only file on
the box that is secret.

## Migrations

Forward-only and idempotent, applied through the container:

```sh
ssh wicked@… 'cd ~/uttt && docker compose exec -T db psql -U uttt -d uttt -f - < 0002_move_created_at.sql'
```

## The game runtime

`rivet-engine` runs the Rivet control plane on `127.0.0.1:6420`, behind Caddy at
`rivet.wickd.xyz`; `uttt-node` is the same image with the `appview-actors` entrypoint and dials
out to it. Two things are easy to miss and cost a deployment each:

- `deploy/rivet/config.json` must be mounted and passed as `--config`: a single instance has to
  name itself the leader datacenter, or storage commands have nowhere to route.
- the storage environment in `compose.yml` (`STORAGE__BALANCING__ENABLED=false`,
  `AUTO_PROVISION_PARTITIONS=1`, shard bounds) is what makes a one-instance depot take ownership
  of its tablet. Without it every command answers `routing_unavailable`, which looks like a
  storage-backend fault and is not.

The node pool must exist before the node connects:

```sh
curl -X PUT http://127.0.0.1:6420/pools/default?namespace=default \
  -H "Authorization: Bearer $RIVET_ADMIN_TOKEN" -H 'Content-Type: application/json' -d '{}'
```

Objects live on a local volume (`rivet_objects`). The bunny S3 backend is configured in `.env`
and ready to switch on: exchange `FILE_SYSTEM__PATH` for the `S3__*` variables when its behaviour
is understood.

## Health

```sh
curl -s https://uttt.wickd.xyz/healthz
curl -s https://uttt.wickd.xyz/client-metadata.json | jq .client_id
curl -s https://uttt.wickd.xyz/xrpc/net.radiantware.uttt.listMyGames?actor=did:plc:…
```

## Game runtime health

```sh
curl -s https://rivet.wickd.xyz/health
curl -s -X PUT http://127.0.0.1:6420/pools/default/nodes?namespace=default -H "Authorization: Bearer $RIVET_ADMIN_TOKEN"
curl -s -X POST https://uttt.wickd.xyz/api/rivet-token | jq '.token | length > 0'
```
