#!/usr/bin/env python3
"""Fast PTY regressions; fixtures never install software or start services."""
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parent.parent
DRIVER = ROOT / 'scripts/test-install-interactive.py'


class InteractiveDriverTests(unittest.TestCase):
    def invoke(self, source, timeout=3, terminate_timeout=.2, *, wait_for_prompt=False):
        # Import in a separate process so PTY output and exit status follow the
        # actual command-line path, while deadline tests finish quickly.
        launcher = '''
import importlib.util, select, sys
spec = importlib.util.spec_from_file_location('driver', sys.argv[1])
driver = importlib.util.module_from_spec(spec)
spec.loader.exec_module(driver)
if '--wait-for-prompt' in sys.argv[5:]:
    fork = driver.pty.fork
    def fork_ready_fixture():
        pid, terminal = fork()
        if pid:
            # The outer subprocess timeout bounds startup. Leave the prompt
            # on the PTY and start the driver's short deadline once it is ready.
            select.select([terminal], [], [])
        return pid, terminal
    driver.pty.fork = fork_ready_fixture
sys.exit(driver.run([sys.executable, '-c', sys.argv[2]], timeout=float(sys.argv[3]), terminate_timeout=float(sys.argv[4])))
'''
        args = [sys.executable, '-c', launcher, str(DRIVER), source, str(timeout), str(terminate_timeout)]
        if wait_for_prompt:
            args.append('--wait-for-prompt')
        return subprocess.run(args, capture_output=True, text=True, timeout=8)

    def test_current_installer_prompt_accepts_personal_default_across_chunks(self):
        source = (ROOT / 'runtime/internal/installation/setup.go').read_text()
        # Read the production prompt so changing its wording breaks this test
        # unless the PTY driver is updated in the same change.
        prompt = re.search(r'e\.UI\.answer\("(Resource preset: [^"]+)"\)', source).group(1)
        result = self.invoke(f'''
import sys, time
prompt = {prompt!r}
print('Installation fixture', flush=True)
sys.stdout.write(prompt[:20]); sys.stdout.flush(); time.sleep(.05)
sys.stdout.write(prompt[20:]); sys.stdout.flush()
assert input() == '', 'Accept the installer default with Enter'
print('PERSONAL_DEFAULT_ACCEPTED', flush=True)
''')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('PERSONAL_DEFAULT_ACCEPTED', result.stdout)

    def test_known_confirmation_is_answered_and_output_drained(self):
        result = self.invoke("print('Apply this installation plan? [y/N] ', end='', flush=True); assert input() == 'y'; print('CONFIRMED', flush=True)")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('CONFIRMED', result.stdout)

    def test_installer_failure_is_preserved(self):
        result = self.invoke("import sys; print('fixture failure', flush=True); sys.exit(7)")
        self.assertEqual(result.returncode, 7)
        self.assertIn('fixture failure', result.stdout)

    def test_exited_leader_preserves_status_and_cleans_remaining_child(self):
        with tempfile.TemporaryDirectory() as directory:
            pid_path = Path(directory) / 'child.pid'
            source = f'''
import os, signal
from pathlib import Path
reader, writer = os.pipe()
if os.fork() == 0:
    os.close(reader)
    signal.signal(signal.SIGHUP, signal.SIG_IGN)
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    for fd in (0, 1, 2):
        os.close(fd)
    Path({str(pid_path)!r}).write_text(str(os.getpid()))
    os.write(writer, b'ready')
    os.close(writer)
    while True:
        signal.pause()
os.close(writer)
os.read(reader, 5)
os.close(reader)
os._exit(7)
'''
            try:
                result = self.invoke(source)
                self.assertEqual(result.returncode, 7, result.stderr)
                self.assertTrue(pid_path.exists())
                deadline = time.monotonic() + 2
                while True:
                    state = subprocess.run(['ps', '-p', pid_path.read_text(), '-o', 'stat='],
                                           capture_output=True, text=True, check=False).stdout.strip()
                    # An orphan may await reaping by init after SIGKILL.
                    if not state or state.startswith('Z'):
                        break
                    self.assertLess(time.monotonic(), deadline, 'PTY child is still running')
                    time.sleep(.05)
            finally:
                if pid_path.exists():
                    try:
                        os.kill(int(pid_path.read_text()), signal.SIGKILL)
                    except ProcessLookupError:
                        pass

    def test_unknown_prompt_times_out_and_reaps_child_ignoring_sigterm(self):
        with tempfile.TemporaryDirectory() as directory:
            pid_path = Path(directory) / 'child.pid'
            source = f'''
import os, signal, time
from pathlib import Path
signal.signal(signal.SIGTERM, signal.SIG_IGN)
Path({str(pid_path)!r}).write_text(f'{{os.getpid()}} {{time.monotonic()}}')
print('Unknown installer question: ', end='', flush=True)
input()
print('UNEXPECTED_ANSWER', flush=True)
'''
            try:
                result = self.invoke(source, timeout=.5, terminate_timeout=.1, wait_for_prompt=True)
                self.assertIn('Unknown installer question: ', result.stdout, result.stderr)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('Interactive installer did not complete', result.stderr)
                self.assertNotIn('UNEXPECTED_ANSWER', result.stdout)
                pid, ready_at = pid_path.read_text().split()
                self.assertLess(time.monotonic() - float(ready_at), 5)
                with self.assertRaises(ProcessLookupError):
                    os.kill(int(pid), 0)
            finally:
                # Bound cleanup even if the driver regresses and the outer
                # subprocess timeout fires; the fixture owns this PTY group.
                if pid_path.exists():
                    try:
                        os.killpg(int(pid_path.read_text().split()[0]), signal.SIGKILL)
                    except ProcessLookupError:
                        pass


if __name__ == '__main__':
    unittest.main()
