// Package dilltest holds shell fragments for synthetic Dill stubs in tests.
package dilltest

// Operation is a POSIX shell prelude for a stub standing in for Dill. When the
// stub is invoked as `operation <op> ...` it defines op_result, which prints one
// dill.operation/1 document that answers that exact request:
//
//	op_result <outcome> <effects>   # prints the document
//
// Put it first in the stub, then call op_result and exit with a matching status.
// Invocations that are not operations are left to the rest of the script.
const Operation = `
if [ "$1" = operation ]; then
  op_name=$2; op_stack=; op_engine=; op_sock=
  op_prev=
  for op_arg in "$@"; do
    case "$op_prev" in
      -p) op_stack=$op_arg;;
      --engine) op_engine=$op_arg;;
      --engine-socket) op_sock=$op_arg;;
    esac
    op_prev=$op_arg
  done
  op_digest=$(printf 'unix://%s' "$op_sock" | (sha256sum 2>/dev/null || shasum -a 256) | cut -d' ' -f1)
  op_result() {
    printf '{"version":"dill.operation/1","operationId":"op_0123456789abcdef0123456789abcdef","operation":"%s","target":{"engine":"%s","endpointDigest":"sha256:%s"},"stack":"%s","outcome":"%s","effects":"%s","changesDetected":false,"resources":[],"resourcesTruncated":false,"errors":[%s]}\n' "$op_name" "$op_engine" "$op_digest" "$op_stack" "$1" "$2" "$3"
  }
fi
`
