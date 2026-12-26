# Coordination state

A private, operator-owned (mode 0700) folder of locks and records that `dill/host` shares with every Dill process on the same Docker daemon. Never delete or replace state, key or lock files while anything uses it. Dill itself removes only the lock of a finished request, and its own record file once the record is in a shared `retired-*.json` file; the record stays for good, so that its ID never runs twice.

How operators inspect and acknowledge old records: [host deploy records](../../docs/commands.md#host-deploy-records).
