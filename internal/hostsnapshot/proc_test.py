"""Run the Linux probe against two deterministic procfs samples, on any host."""

import importlib.util
import os
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "probe", Path(__file__).with_name("proc.py")
)
probe = importlib.util.module_from_spec(spec)
spec.loader.exec_module(probe)


class ProcFixture(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        probe.PROC = str(self.root)
        probe.page_size = 4096
        probe.issues.clear()

    def process(self, pid, start, ticks, rss):
        base = self.root / str(pid)
        base.mkdir(exist_ok=True)
        (base / "fd").mkdir(exist_ok=True)
        (base / "fd" / "5").touch()
        fields = ["0"] * 22
        fields[0], fields[11], fields[19], fields[21] = (
            "S",
            str(ticks),
            str(start),
            str(rss),
        )
        (base / "stat").write_text(f"{pid} (daemon) " + " ".join(fields))

    def test_delta_owner_and_incomplete_visibility(self):
        self.process(11, 52, 64, 3)
        self.process(12, 17, 50, 2)
        before = probe.processes()
        self.process(11, 53, 99, 2)  # reused before second sample
        self.process(12, 17, 70, 3)
        after = probe.processes()
        cpu, rss = probe.rank(before, after, 0.5, 100)
        self.assertEqual([(p["pid"], p["value"]) for p in cpu], [(12, 40)])
        self.assertEqual([p["value"] for p in rss], [12288, 8192])
        net = self.root / "net"
        net.mkdir()
        (net / "tcp").write_text(
            "header\n0: 0100007F:1F90 00000000:0000 0A 0 0 0 0 0 425\n"
        )
        ports = probe.listeners()
        self.assertIn("PORT_PARTIAL", probe.issues)  # other tables unreadable
        self.process(11, 54, 0, 1)  # reused again while scanning file descriptors
        with patch.object(os, "readlink", return_value="socket:[425]"):
            probe.assign_owners(after, ports, time.monotonic())
        self.assertEqual(
            ports,
            [
                {
                    "address": "127.0.0.1",
                    "protocol": "tcp",
                    "port": 8080,
                    "owner": {"pid": 12, "startTicks": 17, "name": "daemon"},
                }
            ],
        )
        self.assertIn("OWNER_PARTIAL", probe.issues)

    def test_unreadable_owner_leaves_listener_visible(self):
        self.process(7, 5, 4, 0)
        ports = [{"inode": "8"}]
        with patch.object(os, "readlink", side_effect=PermissionError):
            probe.assign_owners(probe.processes(), ports, time.monotonic())
        self.assertEqual(ports, [{"owner": None}])
        self.assertIn("OWNER_PARTIAL", probe.issues)


if __name__ == "__main__":
    unittest.main()
