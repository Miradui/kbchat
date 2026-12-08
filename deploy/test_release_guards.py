"""Exercise stop-write guards without touching Docker or a real database."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().with_name('release.sh')

class ReleaseGuards(unittest.TestCase):
    def test_migrate_auto_target_and_status_arguments(self):
        for args, expected in [(['migrate'], ['-timeout', '30m']),
                               (['migrate', '053_chat_session_history_revision.sql'], ['-timeout', '30m', '-migration', '053_chat_session_history_revision.sql']),
                               (['migration-status'], ['-status'])]:
            with self.subTest(args=args), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                (root / 'runtime.env').write_text('COMPOSE_PROJECT_NAME=fixture\n')
                docker = root / 'docker'
                docker.write_text('''#!/bin/sh
case "$*" in
  *" ps -a -q backend") ;;
  *" /app/bin/rag-migrate "*) printf '%s\\n' "$@" > "$FIXTURE_CALLS" ;;
  *) exit 90 ;;
esac
''')
                docker.chmod(0o755)
                env = dict(os.environ, PATH=directory + os.pathsep + os.environ['PATH'],
                           KBCHAT_ENV_FILE=str(root / 'runtime.env'), KBCHAT_OBSERVABILITY='false',
                           FIXTURE_CALLS=str(root / 'calls'))
                result = subprocess.run(['bash', str(SCRIPT)] + args, env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                actual = (root / 'calls').read_text().splitlines()
                self.assertEqual(actual[actual.index('/app/bin/rag-migrate') + 1:], expected)

    def test_automatic_migrate_refuses_live_backend(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'runtime.env').write_text('COMPOSE_PROJECT_NAME=fixture\n')
            docker = root / 'docker'
            docker.write_text('''#!/bin/sh
case "$*" in
  *" ps -a -q backend") echo fixture ;;
  "inspect "*) echo running ;;
  *) touch "$FIXTURE_CALLS"; exit 90 ;;
esac
''')
            docker.chmod(0o755)
            env = dict(os.environ, PATH=directory + os.pathsep + os.environ['PATH'],
                       KBCHAT_ENV_FILE=str(root / 'runtime.env'), KBCHAT_OBSERVABILITY='false', FIXTURE_CALLS=str(root / 'calls'))
            result = subprocess.run(['bash', str(SCRIPT), 'migrate'], env=env, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('Backend is running', result.stderr)
            self.assertFalse((root / 'calls').exists())

    def test_init_refuses_nonempty_unknown_or_failed_table_counts(self):
        for count, status in [('1', '0'), ('', '0'), ('unknown', '0'), ('0', '42')]:
            with self.subTest(count=count, status=status), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                (root / 'runtime.env').write_text('COMPOSE_PROJECT_NAME=fixture\n')
                docker = root / 'docker'
                docker.write_text('''#!/bin/sh
case "$*" in
  *" ps -a -q backend") ;;
  *" up -d --wait postgres redis") ;;
  *" exec -T postgres psql "*) printf '%s\\n' "$FIXTURE_COUNT"; exit "$FIXTURE_STATUS" ;;
  *) echo "unexpected mutation" >> "$FIXTURE_CALLS"; exit 90 ;;
esac
''')
                docker.chmod(0o755)
                env = dict(os.environ, PATH=directory + os.pathsep + os.environ['PATH'],
                           KBCHAT_ENV_FILE=str(root / 'runtime.env'), KBCHAT_OBSERVABILITY='false',
                           FIXTURE_COUNT=count, FIXTURE_STATUS=status, FIXTURE_CALLS=str(root / 'calls'))
                result = subprocess.run(['bash', str(SCRIPT), 'init'], env=env, capture_output=True, text=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse((root / 'calls').exists(), 'must stop before migrations or dimension changes')

    def test_backup_refuses_every_live_or_uncertain_backend_state(self):
        for state in ['running', 'restarting', 'paused', 'removing', 'dead']:
            with self.subTest(state=state), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                (root / 'runtime.env').write_text('COMPOSE_PROJECT_NAME=fixture\n')
                docker = root / 'docker'
                docker.write_text('''#!/bin/sh
case "$*" in
  *" ps -a -q backend") echo fixture-container ;;
  "inspect "*) echo "$FIXTURE_STATE" ;;
  *) echo "unexpected mutation" >> "$FIXTURE_CALLS"; exit 90 ;;
esac
''')
                docker.chmod(0o755)
                env = dict(os.environ, PATH=directory + os.pathsep + os.environ['PATH'],
                           KBCHAT_ENV_FILE=str(root / 'runtime.env'), KBCHAT_OBSERVABILITY='false',
                           FIXTURE_STATE=state, FIXTURE_CALLS=str(root / 'calls'))
                result = subprocess.run(['bash', str(SCRIPT), 'backup', str(root / 'backup')],
                                        env=env, capture_output=True, text=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('Backend is ' + state, result.stderr)
                self.assertFalse((root / 'backup').exists())
                self.assertFalse((root / 'calls').exists())

    def test_docker_inspection_failure_does_not_allow_backup(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'runtime.env').write_text('COMPOSE_PROJECT_NAME=fixture\n')
            docker = root / 'docker'
            docker.write_text('#!/bin/sh\nexit 42\n')
            docker.chmod(0o755)
            env = dict(os.environ, PATH=directory + os.pathsep + os.environ['PATH'],
                       KBCHAT_ENV_FILE=str(root / 'runtime.env'), KBCHAT_OBSERVABILITY='false')
            result = subprocess.run(['bash', str(SCRIPT), 'backup', str(root / 'backup')],
                                    env=env, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse((root / 'backup').exists())

if __name__ == '__main__':
    unittest.main()
