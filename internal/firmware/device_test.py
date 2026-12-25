"""Offline contract tests. Never invoke the system manager or any network endpoint."""
import errno
import hashlib
import shutil
import subprocess
import zipfile
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import device


ZIP = shutil.which("zip")


class AgentTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        ota = root / "sk3-ota"
        ota.mkdir()
        (root / "sk3-ota-cn").mkdir()
        (ota / "release_info.json").write_text('{"version":"3.1.7.1224"}')
        job = root / ".pc-ota-case"
        job.mkdir()
        boot = root / "boot"
        boot.write_text("old")
        log = root / "install.log"
        log.write_text("[INFO] === Update completed ===\n[INFO] === 安装器完成 ===\n", encoding="utf-8")
        (job / "cursor").write_text(json.dumps([log.stat().st_ino, log.stat().st_size]))
        self.state = {"print_stats": {"state": "standby"}, "pause_resume": {"is_paused": False},
                      "virtual_sdcard": {"is_active": False}, "filament_drying": {"state": "idle"},
                      "idle_timeout": {"state": "Idle"}}
        self.run = unittest.mock.Mock(side_effect=lambda *args: unittest.mock.Mock(returncode=int(args[0] == "pgrep")))
        mocks = [
            patch.multiple(device, HOME=root, OTA=ota, LOG=log, BOOT=boot, job=job, create=True,
                           req={"expected": {"identity": "board", "boot": "old", "serial": "ABC"}}),
            patch.object(device, "run", self.run),
            patch.object(device, "session", return_value={}),
            patch.object(device, "identity", return_value="board"),
            patch.object(device, "get", side_effect=lambda route: {"klippy_state": "ready", "busy": False, "status": self.state}),
            patch.object(device, "info", side_effect={"machine_type":"FibreSeeker 3 PRO", "serial_num":"ABC",
                           "firmware_version":"3.1.7.1224", "motherboard_hardware":"2.2"}.get),

            patch.object(device.shutil, "which", return_value=True),
            patch.object(device.os, "getuid", return_value=1000, create=True),
            patch.object(device, "ACCOUNT_HOME", root),
        ]
        for mock in mocks:
            mock.start()
            self.addCleanup(mock.stop)

    def test_health_gate(self):
        self.assertEqual(device.check()["model"], "FibreSeeker 3 PRO")
        for key, field, blocked in [("filament_drying","state","prepared"),("filament_drying","state","drying"),
                                     ("print_stats","state","maintenance"),("print_stats","state","printing"),
                                     ("pause_resume","is_paused",True),("virtual_sdcard","is_active",True)]:
            with patch.dict(self.state[key], {field: blocked}):
                with self.assertRaises(device.Refused):
                    device.check()

    def test_allows_missing_serial(self):
        data = {"machine_type": "FibreSeeker 3 PRO", "firmware_version": "3.1.7.1224", "motherboard_hardware": "2.2"}
        with patch.object(device, "info", side_effect=lambda k: data[k]):
            checked = device.check()
            self.assertEqual(checked["serial"], "")
            device.req["expected"]["serial"] = ""
            device.BOOT.write_text("new")
            self.assertTrue(device.status()["ready"])

    @unittest.skipUnless(ZIP, "requires zip for an encrypted test fixture")
    def test_stage_and_handoff(self):
        # A throwaway fixture with a script that only records its non-secret arguments.
        root = device.HOME
        config = root / "klipper_fs3_pro"
        config.mkdir()
        (config / "printer.cfg").write_text("sample")
        subprocess.run(["zip", "-q", "-P", "fixture", "config.zip", "klipper_fs3_pro/printer.cfg"],
                       cwd=root, check=True)
        package = device.job / "upload.part"
        with zipfile.ZipFile(package, "w") as z:
            z.write(root / "config.zip", "config.zip")
            z.writestr("anisotouch", "fixture")
            z.writestr("fibreseek-installer", """#!/bin/sh
test "$1" = fixture || exit 1
echo "$3 $4" > "$2/observed"
""")
        device.req.update(expected=device.check(), components=["config.zip"], config="klipper_fs3_pro",
                          id="test", sha=hashlib.sha256(package.read_bytes()).hexdigest(), password="fixture")
        with patch.object(device, "stage", device.job / "stage", create=True):
            self.assertTrue(device.prepare()["validated"])
            previous = self.run.side_effect
            processes = []

            def fake_systemd(*args):
                if args[0] == "systemd-run":
                    self.assertNotIn("fixture", args)
                    processes.append(subprocess.Popen(args[args.index("--")+1:]))
                    return unittest.mock.Mock(returncode=0)
                return previous(*args)

            self.run.side_effect = fake_systemd
            self.assertTrue(device.launch()["started"])
            self.assertEqual(processes[0].wait(timeout=5), 0)
            self.assertEqual((device.OTA / "observed").read_text().strip(), "en-US FibreSeeker 3 PRO")
            self.assertTrue((device.job / "previous/release_info.json").exists())

    def test_launch_failure_restores_original_directory(self):
        stage = device.job / "stage"
        stage.mkdir()
        (stage / "example").touch()
        device.req.update(expected=device.check(), id="test")
        previous = self.run.side_effect
        self.run.side_effect = lambda *args: (unittest.mock.Mock(returncode=1)
                                               if args[0] == "systemd-run" else previous(*args))
        with patch.object(device, "stage", stage, create=True), self.assertRaises(device.Refused):
            device.launch()
        self.assertTrue((device.OTA / "release_info.json").is_file())
        self.assertFalse((device.OTA / "example").exists())
        self.assertTrue((stage / "example").exists())

    def test_launch_avoids_renaming_ota_dir_for_overlayfs(self):
        stage = device.job / "stage"
        stage.mkdir()
        (stage / "example").touch()
        device.req.update(expected=device.check(), id="test")
        orig_rename = Path.rename

        def guard_rename(self_path, target):
            if self_path == device.OTA:
                raise OSError(errno.EXDEV, "Invalid cross-device link")
            return orig_rename(self_path, target)

        previous = self.run.side_effect
        self.run.side_effect = lambda *args: (unittest.mock.Mock(returncode=1)
                                               if args[0] == "systemd-run" else previous(*args))
        with patch.object(device, "stage", stage, create=True), \
             patch.object(Path, "rename", autospec=True, side_effect=guard_rename), \
             self.assertRaises(device.Refused):
            device.launch()
        self.assertTrue((device.OTA / "release_info.json").is_file())
        self.assertTrue((stage / "example").exists())

    def test_only_fresh_markers_across_rotation(self):
        self.assertEqual(device.status()["events"], [])
        with device.LOG.open("a", encoding="utf-8") as log:
            log.write("[INFO] === Fibreseek OTA Installer ===\n[INFO] === Start update firmware ===\n")
        device.LOG.rename(str(device.LOG) + ".old")
        device.LOG.write_text("[INFO] === Update completed ===\n[INFO] === 安装器完成 ===\n", encoding="utf-8")
        self.assertEqual(device.status()["events"], [0,4,5,7])
        with device.LOG.open("a", encoding="utf-8") as log:
            log.write("[ERROR] User-visible failure message: simulated\n")
        self.assertTrue(device.status()["failed"])
        device.BOOT.write_text("new")
        self.assertTrue(device.status()["ready"])
        self.run.assert_not_called()


class IdentityTests(unittest.TestCase):
    def test_identity_distinguishes_cloned_machine_id_by_hardware_id(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            mid = root / "machine-id"
            mid.write_text("same-cloned-machine-id\n")
            orig_path = device.Path

            def fake_path(p):
                if p == "/etc/machine-id":
                    return mid
                return orig_path(p)

            with patch.object(device, "Path", side_effect=fake_path), \
                 patch.object(device.os, "getuid", return_value=1000, create=True):
                with patch.object(device, "_hardware_id", return_value="b8b9650fbd9015a1"):
                    id_a = device.identity()
                with patch.object(device, "_hardware_id", return_value="eb01b9e1ec47a3d7"):
                    id_b = device.identity()
                self.assertNotEqual(id_a, id_b)
                with patch.object(device, "_hardware_id", return_value="b8b9650fbd9015a1"):
                    self.assertEqual(id_a, device.identity())

    def test_hardware_id_reads_cpuinfo_serial(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cpuinfo = root / "cpuinfo"
            cpuinfo.write_text("processor\t: 0\nSerial\t\t: b8b9650fbd9015a1\n")
            orig_path = device.Path

            def fake_path(p):
                if p == "/proc/cpuinfo":
                    return cpuinfo
                if p in ("/sys/firmware/devicetree/base/serial-number", "/proc/device-tree/serial-number"):
                    return root / "missing"
                return orig_path(p)

            with patch.object(device, "Path", side_effect=fake_path):
                self.assertEqual(device._hardware_id(), "b8b9650fbd9015a1")


if __name__ == "__main__":
    unittest.main()
