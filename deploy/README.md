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

## Health

```sh
curl -s https://uttt.wickd.xyz/healthz
curl -s https://uttt.wickd.xyz/client-metadata.json | jq .client_id
curl -s https://uttt.wickd.xyz/xrpc/net.radiantware.uttt.listMyGames?actor=did:plc:…
```
