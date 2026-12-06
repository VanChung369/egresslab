"""Print one JSON snapshot of EgressLab's processes and lab objects in this Linux runtime.

Run as root in the runtime, for example through `sudo python3 -I -`. It reads only /proc, /run/netns
and the root namespace's nftables table list: no command line, environment or key. It enters no
namespace and prints counts rather than names or addresses.
"""

import json
import os
import subprocess
import sys
import time
from pathlib import Path

BINARIES = {
    "/usr/local/bin/egresslab-helper": "helper",
    "/usr/local/bin/egresslab-helperctl": "helperctl",
    "/usr/local/bin/egresslab-proxy-dial": "proxy",
    "/usr/local/bin/egresslab-probe": "probe",
    "/usr/local/bin/egresslab-agent": "agent",
}

BOOT_ID = Path("/proc/sys/kernel/random/boot_id")
# Labs and the hop namespaces of double-hop routes; underlay and exit drop tables.
LAB_NAMESPACE_PREFIXES = ("egresslab-lab-", "egresslab-hop-")
UNDERLAY_TABLE_PREFIXES = ("table inet egresslab_ul_", "table inet egresslab_xd_")
DELETED = " (deleted)"


def read_process(path):
    executable = os.readlink(path / "exe")

    if executable.endswith(DELETED):
        executable = executable[:-len(DELETED)]

    component = BINARIES.get(executable)

    if component is None:
        return None

    stat = (path / "stat").read_text()
    # The process name may contain spaces or parentheses.
    fields = stat[stat.rfind(")") + 2:].split()
    ticks = os.sysconf("SC_CLK_TCK")
    page_size = os.sysconf("SC_PAGE_SIZE")

    return {
        "component": component,
        "pid": int(path.name),
        "identity": fields[19],
        "cpu_seconds": (int(fields[11]) + int(fields[12])) / ticks,
        "rss_bytes": int(fields[21]) * page_size,
        "threads": int(fields[17]),
        "fds": len(os.listdir(path / "fd")),
    }


def read_processes(proc=Path("/proc")):
    found = []

    for path in proc.iterdir():
        if not path.name.isdigit():
            continue

        try:
            process = read_process(path)
        except (FileNotFoundError, ProcessLookupError):
            continue

        if process is not None:
            found.append(process)

    return sorted(found, key=lambda p: (p["component"], p["pid"]))


def count_lab_namespaces(run_netns=Path("/run/netns")):
    try:
        names = os.listdir(run_netns)
    except FileNotFoundError:
        return 0

    return sum(1 for name in names if name.startswith(LAB_NAMESPACE_PREFIXES))


def count_underlay_tables(listing):
    return sum(1 for line in listing.splitlines() if line.strip().startswith(UNDERLAY_TABLE_PREFIXES))


def snapshot():
    listing = subprocess.run(["nft", "list", "tables"], capture_output=True, text=True, timeout=10,
                             check=True).stdout

    return {
        "boot_id": BOOT_ID.read_text().strip(),
        "clock": time.monotonic(),
        "processes": read_processes(),
        "namespaces": count_lab_namespaces(),
        "underlay_tables": count_underlay_tables(listing),
    }


def main():
    if os.geteuid() != 0:
        print("resource-snapshot-linux: run as root", file=sys.stderr)
        sys.exit(2)

    json.dump(snapshot(), sys.stdout)
    print()


if __name__ == "__main__":
    main()
