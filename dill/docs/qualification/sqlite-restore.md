# Disposable SQLite backup/isolated restore qualification

The integration fixture creates unique external source, transfer, and destination volumes, checks each name is fresh, and verifies source and destination container mounts before database writes/copy. It writes a baseline row using parameterized SQL, captures the running source with SQLite's online backup API using a read-only source connection, then writes a source-only post-backup row. After validating the destination mount, it copies the backup and verifies integrity and the exact baseline-only row set, then proves independent writes. Cleanup stops stacks before removing only fixture volumes.

Run against an explicitly selected disposable Docker or Podman engine:

```sh
DILL_TEST_ENGINE=docker make integration-test DILL_TEST_RUN=TestSQLiteOnlineBackupIsolatedRestore
# or
DILL_TEST_ENGINE=podman make integration-test DILL_TEST_RUN=TestSQLiteOnlineBackupIsolatedRestore
```

The test is registered under the `integration` build tag; ordinary offline tests skip it. The selected engine must be available and have `docker.io/library/python:3.12-alpine`. No credentials or production data are used. This synthetic qualification does not establish crash durability, application-wide consistency, recovery-point objectives, or live rollback.
