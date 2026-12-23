# Coordination state

A private, operator-owned (mode 0700) directory of locks and records that
`dill/host` shares with every Dill process on the same Docker daemon.

It also reads the journal of the removed `dill operation` command. Nothing writes
that journal any more. A record that is still unresolved, malformed or
unreadable refuses a host operation on its stack until someone has checked what
really happened on the engine and acknowledged it:

```sh
dill coordination inspect --state-dir /absolute/private/state \
  --daemon-id DAEMON_ID --stack STACK

dill coordination acknowledge --state-dir /absolute/private/state \
  --daemon-id DAEMON_ID --stack STACK --operation-id op_INSPECTED_ID --inspected
```

`--target-id` takes a recorded daemon fingerprint in place of `--daemon-id`. A
reservation on a resource shared between stacks is named with
`--resource-kind` and `--resource-name` in place of `--stack`.

Both commands print one JSON object `{version,record,error}` and open no engine
and no configuration. They never replay, repair or undo anything. Exit 2 is a
usage error and 1 an operational one. Never delete or replace state, key or lock
files while anything is using the directory.
