"""One-shot helper, sent over a trusted SSH channel. No daemon is installed."""
import errno
import hashlib
import json
import os
import re
import shutil
import socket
import stat
import subprocess
import sys
import urllib.request
import zipfile
from pathlib import Path, PurePosixPath

HOME = Path.home()
ACCOUNT_HOME = Path("/home/anisoprint")
OTA = HOME / "sk3-ota"
LOG = HOME / "printer_data/logs/fibreseek_install.log"
BOOT = Path("/proc/sys/kernel/random/boot_id")


class Refused(Exception):
    pass


def require(ok, reason):
    if not ok:
        raise Refused(reason)


def run(*args):
    return subprocess.run(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                          stderr=subprocess.DEVNULL, timeout=12, text=True)


def get(route):
    with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(
            "http://127.0.0.1:%d%s" % (port, route), timeout=4) as response:
        return json.load(response)["result"]


def info(key):
    return str(get("/server/database/item?namespace=fibretouch&key=" + key)["value"] or "")


def optional_info(key, default=""):
    try:
        return info(key) or default
    except Exception:
        return default


def session():
    pid = run("pgrep", "-u", str(os.getuid()), "-xo", "anisotouch").stdout.strip()
    require(pid.isdigit(), "未找到运行中的 SK3 上位机")
    env = dict(item.split("=", 1) for item in Path("/proc", pid, "environ").read_text().split("\0") if "=" in item)
    display = env.get("DISPLAY", ":0")
    auth = env.get("XAUTHORITY", str(HOME / ".Xauthority"))
    runtime = "/run/user/%d" % os.getuid()
    require(re.fullmatch(r":\d+(?:\.\d+)?", display) and Path(auth).is_file()
            and Path("/tmp/.X11-unix/X" + display[1:].split(".")[0]).is_socket(), "图形会话不可用")
    os.environ.update(DISPLAY=display, XAUTHORITY=auth, XDG_RUNTIME_DIR=runtime,
                      DBUS_SESSION_BUS_ADDRESS="unix:path=" + runtime + "/bus")
    require(run("systemctl", "--user", "show-environment").returncode == 0, "用户 systemd 不可用")
    return {"DISPLAY": display, "XAUTHORITY": auth, "QT_QPA_PLATFORM": "xcb",
            "FIBRESEEK_INSTALLER_SCOPED": "1"}


def _hardware_id():
    for path in ("/sys/firmware/devicetree/base/serial-number", "/proc/device-tree/serial-number"):
        try:
            val = Path(path).read_text(errors="ignore").replace("\x00", "").strip()
            if val and set(val) != {"0"}:
                return val
        except OSError:
            pass
    try:
        for line in Path("/proc/cpuinfo").read_text(errors="ignore").splitlines():
            k, sep, v = line.partition(":")
            if sep and k.strip().lower() == "serial":
                val = v.strip()
                if val and set(val) != {"0"}:
                    return val
    except OSError:
        pass
    macs = []
    try:
        for iface in sorted(Path("/sys/class/net").iterdir()):
            if not (iface / "device").exists():
                continue
            try:
                mac = (iface / "address").read_text(errors="ignore").strip().lower()
                if mac and mac != "00:00:00:00:00:00":
                    macs.append(mac)
            except OSError:
                pass
    except OSError:
        pass
    return ",".join(macs)


def identity():
    parts = [Path("/etc/machine-id").read_text().strip(), str(os.getuid())]
    hw = _hardware_id()
    if hw:
        parts.append(hw)
    return hashlib.sha256(":".join(parts).encode()).hexdigest()


def check():
    require(os.getuid() != 0 and HOME == ACCOUNT_HOME, "请使用 anisoprint 账户")
    require(all(shutil.which(x) for x in ("python3", "sudo", "unzip", "systemd-run", "systemctl", "pgrep")), "缺少安装工具")
    require(run("sudo", "-n", "true").returncode == 0, "缺少免交互 sudo 权限")
    session()
    require(OTA.is_dir() and not OTA.is_symlink() and (OTA / "release_info.json").is_file()
            and not (OTA / "release_info.json").is_symlink() and (HOME / "sk3-ota-cn").is_dir()
            and not (HOME / "sk3-ota-cn").is_symlink(), "升级目录或发布信息异常")
    require(not any(x.name != "release_info.json" for x in OTA.iterdir()), "升级目录有未处理文件")
    require(run("pgrep", "-f", "^(/[^ ]*/)?fibreseek-installer( |$)").returncode == 1, "安装器已运行")
    require(get("/server/info")["klippy_state"] == "ready", "Klipper 未就绪")
    require(get("/machine/update/status")["busy"] is False, "设备正在更新")
    state = get("/printer/objects/query?print_stats=state&filament_drying=state&idle_timeout=state&pause_resume=is_paused&virtual_sdcard=is_active")["status"]
    require(state["filament_drying"]["state"] == "idle", "烘干流程占用中")
    require(state["print_stats"]["state"] in ("standby", "complete", "cancelled")
            and state["pause_resume"]["is_paused"] is False and state["virtual_sdcard"]["is_active"] is False
            and state["idle_timeout"]["state"] in ("Ready", "Idle"), "设备打印、暂停或维护中")
    current = info("firmware_version")
    require(current and json.loads((OTA / "release_info.json").read_text())["version"].lstrip("v") == current.lstrip("v"),
            "当前固件版本与发布信息不一致")
    sn = optional_info("serial_num")
    return dict(current=current, model=info("machine_type"), hw=float(info("motherboard_hardware")),
                serial=sn, boot=BOOT.read_text().strip(), identity=identity(), free=shutil.disk_usage(HOME).free)


def validate(z):
    names = set()
    total = 0
    for entry in z.infolist():
        name = entry.filename.rstrip("/")
        parts = name.split("/")
        require(name not in names and not any(x in ("", ".", "..", "fibretouch-factory.zero") for x in parts)
                and "\\" not in name and ":" not in name and not PurePosixPath(name).is_absolute()
                and stat.S_IFMT(entry.external_attr >> 16) in (0, stat.S_IFREG, stat.S_IFDIR), "固件含异常路径或工厂标记")
        names.add(name)
        total += entry.file_size
    require(total <= 8 * 1024 ** 3, "解压内容过大")
    return total


def emit(progress, message):
    print(json.dumps({"progress": progress, "message": message}), flush=True)


def probe_entry(z):
    entries = [e for e in z.infolist() if not e.is_dir()]
    encrypted = [e for e in entries if (e.flag_bits & 1) and e.file_size > 0]
    if encrypted:
        return min(encrypted, key=lambda e: e.file_size)
    non_empty = [e for e in entries if e.file_size > 0]
    if non_empty:
        return min(non_empty, key=lambda e: e.file_size)
    return entries[0] if entries else None


def prepare():
    emit(31, "正在校验上传包 SHA-256")
    digest = hashlib.sha256()
    with (job / "upload.part").open("rb") as f:
        for chunk in iter(lambda: f.read(262144), b""):
            digest.update(chunk)
    require(digest.hexdigest() == req["sha"], "上传校验失败")
    emit(33, "正在解压固件包")
    stage.mkdir(mode=0o700)
    with zipfile.ZipFile(job / "upload.part") as z:
        require(shutil.disk_usage(HOME).free > validate(z) + (256 << 20), "设备解压空间不足")
        unzip_bin = shutil.which("unzip")
        if isinstance(unzip_bin, str):
            res = subprocess.run(
                [unzip_bin, "-q", "-o", str(job / "upload.part"), "-d", str(stage)],
                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
            )
            require(res.returncode == 0, "固件解压失败")
        else:
            for entry in z.infolist():
                dest = Path(z.extract(entry, stage))
                if not entry.is_dir():
                    dest.chmod(0o755 if entry.external_attr >> 16 & 0o111 else 0o644)
    for name in ("anisotouch", "fibreseek-installer"):
        (stage / name).chmod(0o755)
    expanded = 0
    total_comps = len(req["components"])
    for idx, name in enumerate(req["components"], 1):
        pct = 34 + (idx * 5) // max(total_comps, 1)
        emit(pct, f"正在验证组件与安装密码 ({idx}/{total_comps}): {name}")
        with zipfile.ZipFile(stage / name) as z:
            expanded += validate(z)
            require(shutil.disk_usage(HOME).free > expanded + (256 << 20), "组件安装空间不足")
            if name == "anisotouch-config.zip":
                require(z.getinfo(req["config"] + "/printer.cfg").flag_bits & 1, "缺少加密的机型配置")
            z.setpassword(req["password"].encode())
            entry = probe_entry(z)
            if entry is not None:
                try:
                    with z.open(entry) as stream:
                        while stream.read(65536):
                            pass
                except (RuntimeError, zipfile.BadZipFile):
                    raise Refused("安装密码错误或组件损坏")
    emit(39, "正在清理临时上传文件")
    (job / "upload.part").unlink()
    return {"validated": True}


# The service receives the password over a private Unix socket. The legacy
# installer itself requires argv[1], but no SSH command or unit contains it.
EXEC = """
import json, os, socket, sys
s = socket.socket(socket.AF_UNIX)
s.connect(sys.argv[1])
with s.makefile('rb') as stream:
    password, env = json.load(stream)
s.close()
os.environ.update(env)
os.execv(sys.argv[2], [sys.argv[2],password]+sys.argv[3:])
"""


def launch():
    expected = req["expected"]
    env = session()
    try:
        lang = info("language") or "en-US"
    except Exception:
        lang = "en-US"
    if not re.fullmatch("[a-z]{2}-[A-Z]{2}", lang):
        lang = "en-US"
    now = check()
    require(all(now[k] == expected[k] for k in ("boot", "serial", "current", "model", "hw", "identity")),
            "设备信息发生变化，已停止安装")
    old = job / "previous"
    old.mkdir(mode=0o700, exist_ok=True)
    with socket.socket(socket.AF_UNIX) as sock:
        sock.bind(str(job / "ipc"))
        sock.listen(1)
        sock.settimeout(15)
        before = LOG.stat() if LOG.exists() else None
        (job / "cursor").write_text(json.dumps([before.st_ino, before.st_size] if before else [0, 0]))
        shutil.copy2(OTA / "release_info.json", stage / "release_info.json")
        moved_old, moved_stage = [], []
        try:
            # Move contents rather than renaming OTA itself; on OverlayFS (redirect_dir=N),
            # renaming a directory present in lowerdir fails with EXDEV.
            for item in list(OTA.iterdir()):
                dst = old / item.name
                item.rename(dst)
                moved_old.append((dst, OTA / item.name))
            for item in list(stage.iterdir()):
                dst = OTA / item.name
                item.rename(dst)
                moved_stage.append((dst, stage / item.name))
            result = run("systemd-run", "--user", "--collect", "--unit=pc-ota-" + req["id"],
                         "--", sys.executable, "-c", EXEC, str(job / "ipc"), str(OTA / "fibreseek-installer"),
                         str(OTA), lang, now["model"])
            require(result.returncode == 0, "无法启动独立安装任务")
            conn, _ = sock.accept()
        except Exception:
            for dst, src in moved_stage:
                if dst.exists():
                    dst.rename(src)
            for dst, src in moved_old:
                if dst.exists():
                    dst.rename(src)
            (job / "cursor").unlink(missing_ok=True)
            raise Refused("安装器启动失败，已恢复升级目录")
        with conn:
            conn.sendall(json.dumps([req["password"], env]).encode())
    return {"started": True}


def status():
    boot = BOOT.read_text().strip()
    require(req["expected"]["identity"] == identity(), "设备身份变化")
    if boot != req["expected"]["boot"]:
        require(optional_info("serial_num") == req["expected"]["serial"], "设备序列号发生变化")
        return dict(boot=boot, ready=get("/server/info")["klippy_state"] == "ready", current=info("firmware_version"))
    inode, offset = json.loads((job / "cursor").read_text())
    data = b""
    for f in (Path(str(LOG)+".old"), LOG):
        if not f.exists():
            continue
        if inode and inode != f.stat().st_ino:
            continue
        if not inode and f != LOG:
            continue
        with f.open("rb") as stream:
            stream.seek(offset)
            data += stream.read(16 << 20)
        inode, offset = 0, 0
    require(not inode or not LOG.exists(), "本次日志已轮转，无法确认")
    lines = data.decode(errors="replace").splitlines()
    marks = [line.split("] ", 1)[-1].strip() for line in lines if "] " in line]
    # Never return arbitrary command lines, file paths or credentials.
    phases = ["=== Fibreseek OTA Installer ===", "=== Start processing ZIP files ===",
              "=== Start linking configuration files ===", "=== Start update anisotouch executable ===",
              "=== Start update firmware ===", "=== Update completed ===", "=== Update failed ===",
              "=== 安装器完成 ==="]
    events = [phases.index(m) for m in marks if m in phases]
    failed = any(m.startswith("User-visible failure message:") or "installation aborted" in m
                 or m.startswith("Hardware version check failed") for m in marks)
    release = ""
    if (OTA / "release_info.json").is_file():
        release = json.loads((OTA / "release_info.json").read_text())["version"]
    return dict(boot=boot, events=events, failed=failed, release=release)


def action():
    if mode == "check":
        return check()
    require(re.fullmatch("[0-9a-f-]{36}", req["id"]), "任务编号无效")
    require(job.is_dir() and not job.is_symlink() and job.stat().st_uid == os.getuid(), "任务目录不可用")
    if mode == "clean":
        require(req["expected"]["identity"] == identity(), "设备身份变化")
        require(not (job / "cursor").exists() or BOOT.read_text().strip() != req["expected"]["boot"], "安装任务尚未重启")
        shutil.rmtree(job)
        return {}
    if mode == "status":
        return status()
    if mode == "reboot":
        result = status()
        events = result.get("events", [])
        require(events[:1] == [0] and events.count(0) == 1 and 6 not in events
                and events[-2:] == [5, 7] and not result["failed"]
                and result["release"].lstrip("v") == req["target"].lstrip("v"), "未确认安装完成")
        with (job / "reboot").open("x") as token:
            token.write("requested")
        require(run("sudo", "-n", "systemctl", "reboot").returncode == 0, "系统拒绝重启")
        return {}
    require(identity() == req["expected"]["identity"] and BOOT.read_text().strip() == req["expected"]["boot"], "设备身份或启动状态变化")
    if mode == "prepare":
        return prepare()
    if mode == "launch":
        return launch()
    raise Refused("未知操作")


if __name__ == "__main__":
    os.umask(0o077)
    req = json.load(sys.stdin)
    mode, port = req["mode"], req["port"]
    job = HOME / (".pc-ota-" + req["id"])
    stage = job / "stage"
    try:
        print(json.dumps(action()))
    except Refused as exc:
        print(json.dumps({"error": str(exc)}))
    except OSError as exc:
        code = errno.errorcode.get(exc.errno, exc.errno) if exc.errno else ""
        detail = f"{type(exc).__name__}[{code}]" if code else type(exc).__name__
        print(json.dumps({"error": "设备操作异常 " + detail}))
    except Exception as exc:
        print(json.dumps({"error": "设备操作异常 " + type(exc).__name__}))
