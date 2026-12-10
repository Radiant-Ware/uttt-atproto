# Database deployment

`compose.yml` runs Postgres 17 for the appview and the indexer on the same machine. It is the
file that is deployed at `/home/wicked/uttt/compose.yml` on the VPS, with the same
`POSTGRES_PASSWORD` in a `0600` `.env` next to it.

```sh
cd ~/uttt
docker compose up -d
docker compose exec -T db psql -U uttt -d uttt -f - < 0001_init.sql   # from deploy/migrations/
```

The port is published to `127.0.0.1:5432` only: nothing outside the host needs the database, so
there is no TLS to configure and `sslmode=disable` is correct rather than lazy (HOSTING-1 in
`docs/DECISIONS.md`). Development from another machine goes through an SSH tunnel:

```sh
ssh -L 5433:127.0.0.1:5432 wicked@esprit   # then DATABASE_URL on 127.0.0.1:5433
```

Backups are a convenience, not a preservation requirement: every game can be rebuilt from the
players' repositories with `listRecords`, which is what the indexer's backfill does.
