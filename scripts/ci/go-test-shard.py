#!/usr/bin/env python3
"""Run one shard of the Go tests, so CI can spread the suite over parallel jobs.

Every shard lists the same tests and computes the same plan, so the shards together run
every listed test exactly once and none twice. The plan balances by the recorded
durations in scripts/ci/test-durations.json: a package recorded at under SPLIT_SECONDS
stays whole, any other is split by top-level test (its subtests stay with their test).
The file holds each package's total ("_package") and, for a split package, the seconds of
every test that takes a second or more, with "_default" for the rest. A test or package
the file does not know counts as DEFAULT_TEST_SECONDS a test, so a new one only makes the
balance a little worse; it is never skipped.

  go-test-shard.py --shard 1 --total 6 -race -timeout 0 -- ./...
      Run shard 1 and print its `go test -json` output.
  go-test-shard.py --plan --total 6 -race -- ./...
      Print the whole plan without running it.
  go-test-shard.py --check DIR --total 6 -race -- ./...
      Read every shard's saved output from DIR (go-test-<shard>.json) and fail unless
      every listed test finished exactly once across the shards.
  go-test-shard.py --record GO_TEST_JSON...
      Rewrite the durations file from saved outputs.

The approach is the one in the core repository's scripts/ci/go-test-shard.py.
"""
import argparse
import json
import re
import subprocess
import sys
import threading
from pathlib import Path

MODULE = "github.com/CharitonMedia/togavsu-intake"
SPLIT_SECONDS = 90.0
DEFAULT_TEST_SECONDS = 10.0
ROOT = Path(__file__).resolve().parents[2]
DURATIONS = ROOT / "scripts" / "ci" / "test-durations.json"


def short(pkg):
    """The package's key in the durations file: its path inside the module, "." for the root."""
    return pkg.removeprefix(MODULE).lstrip("/") or "."


def list_tests(flags, pkgs):
    """Return {import path: [test names]} for pkgs, compiled with flags (so the run reuses the build)."""
    out = subprocess.run(["go", "test", *flags, "-list", "."] + pkgs, cwd=ROOT,
                         capture_output=True, text=True)
    if out.returncode != 0:
        sys.stderr.write(out.stdout)
        sys.stderr.write(out.stderr)
        sys.exit("go test -list failed")
    tests, pending = {}, []
    for line in out.stdout.splitlines():
        if line.startswith("ok ") or line.startswith("ok\t"):
            tests[line.split()[1]] = pending
            pending = []
        elif line.startswith("?"):
            tests[line.split()[1]] = []
            pending = []
        elif re.match(r"^(Test|Example|Fuzz)\w*$", line):
            pending.append(line)
        elif line.strip():
            sys.exit(f"unexpected go test -list output: {line}")
    if pending:
        sys.exit(f"go test -list named tests without a package: {pending[:5]}")
    return tests


def plan(tests, durations, total):
    units = []  # (estimate, package, test or None for the whole package)
    for pkg, names in sorted(tests.items()):
        if not names:
            continue
        known = durations.get(short(pkg))
        if known is not None and float(known.get("_package", 0)) <= SPLIT_SECONDS:
            units.append((float(known.get("_package", 0)), pkg, None))
            continue
        known = known or {}
        default = float(known.get("_default", DEFAULT_TEST_SECONDS))
        units.extend((float(known.get(n, default)), pkg, n) for n in names)
    units.sort(key=lambda u: (-u[0], u[1], u[2] or ""))
    load = [0.0] * total
    shards = [[] for _ in range(total)]
    for est, pkg, name in units:
        i = min(range(total), key=lambda k: (load[k], k))
        load[i] += est
        shards[i].append((pkg, name))
    # Coverage check: every listed test lands in exactly one shard.
    seen = {}
    for i, units_i in enumerate(shards):
        for pkg, name in units_i:
            for n in ([name] if name else tests[pkg]):
                key = (pkg, n)
                if key in seen:
                    sys.exit(f"plan error: {pkg} {n} is in shards {seen[key] + 1} and {i + 1}")
                seen[key] = i
    missing = [(p, n) for p, ns in tests.items() for n in ns if (p, n) not in seen]
    if missing:
        sys.exit(f"plan error: not planned: {missing[:5]}")
    return shards, load


def commands(units, flags):
    whole, partial = [], {}
    for pkg, name in units:
        if name is None:
            whole.append(pkg)
        else:
            partial.setdefault(pkg, []).append(name)
    cmds = []
    if whole:
        cmds.append(["go", "test", "-json", *flags] + sorted(whole))
    for pkg, names in sorted(partial.items()):
        cmds.append(["go", "test", "-json", *flags, "-run", "^(" + "|".join(sorted(names)) + ")$", pkg])
    return cmds


def run_all(cmds):
    """Run the commands side by side, as `go test ./...` runs packages, printing whole lines."""
    lock = threading.Lock()
    codes = [None] * len(cmds)

    def run(i, cmd):
        proc = subprocess.Popen(cmd, cwd=ROOT, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        for line in proc.stdout:
            with lock:
                sys.stdout.write(line if line.endswith("\n") else line + "\n")
                sys.stdout.flush()
        codes[i] = proc.wait()

    threads = [threading.Thread(target=run, args=(i, c)) for i, c in enumerate(cmds)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    return sum(1 for c in codes if c != 0)


def finished(logs):
    """Return {(package, top-level test): times it finished} from saved `go test -json` outputs."""
    count = {}
    for log in logs:
        for line in Path(log).read_text().splitlines():
            if not line.startswith("{"):
                continue
            try:
                ev = json.loads(line)
            except ValueError:
                continue
            test = ev.get("Test", "")
            if ev.get("Action") in ("pass", "fail", "skip") and test and "/" not in test:
                key = (ev.get("Package", ""), test)
                count[key] = count.get(key, 0) + 1
    return count


def check(directory, tests, total):
    logs = [Path(directory) / f"go-test-{i}.json" for i in range(1, total + 1)]
    absent = [str(p) for p in logs if not p.is_file()]
    if absent:
        sys.exit(f"shard output missing: {absent}")
    count = finished(logs)
    listed = {(p, n) for p, ns in tests.items() for n in ns}
    never = sorted(k for k in listed if count.get(k, 0) == 0)
    twice = sorted(k for k in listed if count.get(k, 0) > 1)
    unlisted = sorted(k for k in count if k not in listed)
    for label, keys in (("ran in no shard", never), ("ran more than once", twice), ("ran but is not listed", unlisted)):
        for pkg, name in keys:
            print(f"{label}: {pkg} {name}")
    print(f"Shard coverage: listed={len(listed)} ran_once={len(listed) - len(never) - len(twice)} missing={len(never)} repeated={len(twice)} unlisted={len(unlisted)}")
    return 1 if never or twice or unlisted else 0


def record(logs):
    """Rewrite DURATIONS from `go test -json` output files."""
    seconds = {}
    for log in logs:
        for line in Path(log).read_text().splitlines():
            if not line.startswith("{"):
                continue
            try:
                ev = json.loads(line)
            except ValueError:
                continue
            test = ev.get("Test", "")
            if ev.get("Action") in ("pass", "fail") and test and "/" not in test:
                seconds.setdefault(short(ev["Package"]), {})[test] = float(ev.get("Elapsed", 0))
    entries = {}
    for pkg, tests in sorted(seconds.items()):
        total = sum(tests.values())
        entry = {"_package": round(total)}
        if total > SPLIT_SECONDS:
            small = [t for t in tests.values() if t < 1.0]
            entry["_default"] = round(sum(small) / len(small), 2) if small else 0
            entry.update({n: round(t) for n, t in sorted(tests.items()) if t >= 1.0})
        entries[pkg] = entry
    DURATIONS.write_text(json.dumps(entries, indent=1, sort_keys=True) + "\n")
    print(f"recorded {len(entries)} packages, {sum(len(t) for t in seconds.values())} tests")
    return 0


def main():
    argv = sys.argv[1:]
    if argv[:1] == ["--record"]:
        if len(argv) < 2:
            sys.exit("usage: go-test-shard.py --record GO_TEST_JSON...")
        return record(argv[1:])
    if "--" not in argv:
        sys.exit("usage: go-test-shard.py --shard I --total N [go test flags] -- PACKAGES")
    split = argv.index("--")
    head, pkgs = argv[:split], argv[split + 1:]
    ap = argparse.ArgumentParser(allow_abbrev=False)
    ap.add_argument("--shard", type=int)
    ap.add_argument("--total", type=int, required=True)
    ap.add_argument("--plan", action="store_true")
    ap.add_argument("--check", metavar="DIR")
    args, flags = ap.parse_known_args(head)
    if len(pkgs) == 1 and pkgs[0] == "./...":
        pkgs = subprocess.run(["go", "list", "./..."], cwd=ROOT, capture_output=True,
                              text=True, check=True).stdout.split()
    tests = list_tests(flags, pkgs)
    if args.check:
        return check(args.check, tests, args.total)
    durations = json.loads(DURATIONS.read_text()) if DURATIONS.exists() else {}
    shards, load = plan(tests, durations, args.total)
    if args.plan:
        for i, units in enumerate(shards, 1):
            print(f"shard {i}: ~{load[i - 1]:.0f}s, {sum(len(tests[p]) if n is None else 1 for p, n in units)} tests")
            for cmd in commands(units, flags):
                print("   ", " ".join(cmd)[:300])
        return 0
    if args.shard is None or not 1 <= args.shard <= args.total:
        sys.exit("--shard must be between 1 and --total")
    mine = shards[args.shard - 1]
    count = sum(len(tests[p]) if n is None else 1 for p, n in mine)
    print(f"Go test shard {args.shard}/{args.total}: {count} of {sum(len(n) for n in tests.values())} top-level tests, ~{load[args.shard - 1]:.0f}s by the recorded durations")
    failed = run_all(commands(mine, flags))
    if failed:
        print(f"Go test shard {args.shard}/{args.total}: {failed} go test run(s) failed")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
