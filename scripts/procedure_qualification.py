"""Guard test-only Procedure qualification against running on another daemon."""
import os
from pathlib import Path
import subprocess


def disposable_context():
    context = os.environ.get('BRINE_PROCEDURE_TEST_CONTEXT')
    expected_id = os.environ.get('BRINE_PROCEDURE_TEST_DAEMON_ID')
    if context != 'colima-paired-fc-docker' or not expected_id:
        raise ValueError('set the dedicated Procedure qualification context and verified daemon ID')
    socket = Path.home() / '.colima/paired-fc-docker/docker.sock'
    endpoint = subprocess.check_output(
        ['docker', 'context', 'inspect', context, '--format', '{{.Endpoints.docker.Host}}'],
        text=True, timeout=5).strip()
    if endpoint != f'unix://{socket}' or not socket.is_socket():
        raise ValueError('refusing unexpected qualification endpoint')
    identity = subprocess.check_output(
        ['docker', '--context', context, 'info', '--format', '{{.ID}} {{.Name}} {{.Architecture}}'],
        text=True, timeout=5).strip()
    if identity != f'{expected_id} colima-paired-fc-docker aarch64':
        raise ValueError('refusing unexpected qualification daemon')
    return context


if __name__ == '__main__':
    try:
        print(disposable_context())
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        raise SystemExit(str(exc)) from None
