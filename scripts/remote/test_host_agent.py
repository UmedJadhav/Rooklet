"""Run locally without root; cgroup paths are redirected to a temporary tree."""
import base64
import importlib.util
import pathlib
import tempfile
import subprocess
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("host_agent", pathlib.Path(__file__).with_name("host-agent.py"))
agent = importlib.util.module_from_spec(spec)
spec.loader.exec_module(agent)


class HostAgentTest(unittest.TestCase):
    def test_cleanup_removes_sensitive_state_when_cgroup_removal_fails(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory) / "rooklet-phase11-1234567890abcdef"
            root.mkdir()
            (root / "private.key").write_text("test-only")
            cgroups = pathlib.Path(directory) / "cgroups"
            group = cgroups / root.name
            group.mkdir(parents=True)
            (group / "cgroup.kill").write_text("")
            (group / "cgroup.events").write_text("populated 0")
            original_path = pathlib.Path
            def redirect(value):
                return cgroups if value == "/sys/fs/cgroup" else original_path(value)
            def capture_before_kill(*args):
                self.assertEqual((group / "cgroup.kill").read_text(), "")
                self.assertTrue((root / "private.key").exists())
                return {"Tasks": [{"PID": 42, "State": "D"}]}
            with mock.patch.object(agent.pathlib, "Path", side_effect=redirect), mock.patch.object(agent, "snapshot", side_effect=capture_before_kill):
                result = agent.action(root, {"action": "cleanup"})
            self.assertEqual(result["before_kill"]["Tasks"][0]["State"], "D")
            self.assertFalse(result["clean"])
            self.assertTrue(result["private_state_removed"])
            self.assertEqual(result["failures"], ["cgroup:OSError"])
            self.assertFalse(root.exists())

    def test_snapshot_timeout_is_bounded_and_does_not_emit_error_payload(self):
        with mock.patch.object(agent.subprocess, "run", side_effect=subprocess.TimeoutExpired("secret command", 2)) as call:
            result = agent.snapshot(pathlib.Path("/owned"), pathlib.Path("/scoped"))
        self.assertEqual(result, {"Unavailable": True, "error": "TimeoutExpired"})
        self.assertEqual(call.call_args.kwargs["timeout"], 2)

    def test_write_rejects_traversal_and_symlinks(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory) / "rooklet-phase11-1234567890abcdef"
            root.mkdir()
            outside = pathlib.Path(directory) / "outside"
            outside.write_text("unchanged")
            (root / "link").symlink_to(outside)
            for target in ["../outside", str(outside), "link"]:
                with self.assertRaises(ValueError):
                    agent.action(root, {"action": "write", "path": target, "data": base64.b64encode(b"replace").decode()})
            self.assertEqual(outside.read_text(), "unchanged")

    def test_root_requires_absolute_run_identifier(self):
        for value in ["relative", "/", "/home/phoneperoot", "/tmp/rooklet-phase11-invalid"]:
            with self.assertRaises(ValueError):
                agent.scoped_root(value)


if __name__ == "__main__":
    unittest.main()
