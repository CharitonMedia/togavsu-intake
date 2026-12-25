#!/usr/bin/env python3
"""Summarize `go test -json` output read from standard input.

Passing tests are counted and their output dropped. A failed or skipped test is named
with its output, a failed package lists the tests it interrupted, and the last lines
give the totals. Lines that are not JSON are printed as they are.
"""
import json, sys
top = {"pass": 0, "fail": 0, "skip": 0}
all_t = {"pass": 0, "fail": 0, "skip": 0}
pkgs = {"pass": 0, "fail": 0, "skip": 0}
build_failed = 0
pkg_counts = {}
test_out = {}
pkg_out = {}
started = set()
interrupted = set()
for line in sys.stdin:
    try:
        ev = json.loads(line)
    except ValueError:
        sys.stdout.write(line)
        continue
    act = ev.get("Action", "")
    pkg = ev.get("Package", "")
    test = ev.get("Test", "")
    key = (pkg, test)
    if act in ("build-output", "build-fail"):
        txt = ev.get("Output", "")
        if txt:
            sys.stdout.write(txt)
        if act == "build-fail":
            build_failed += 1
            imp = ev.get("ImportPath", pkg)
            print(f"BUILD-FAIL {imp}")
    elif act == "output":
        txt = ev.get("Output", "")
        if test:
            test_out.setdefault(key, []).append(txt)
        else:
            pkg_out.setdefault(pkg, []).append(txt)
    elif test:
        if act == "run":
            started.add(key)
        elif act in ("pass", "fail", "skip"):
            started.discard(key)
            all_t[act] += 1
            if "/" not in test:
                top[act] += 1
                pkg_counts.setdefault(pkg, {"pass": 0, "fail": 0, "skip": 0})[act] += 1
            if act == "pass":
                test_out.pop(key, None)
            elif act == "fail":
                print(f"FAIL {pkg} {test}")
                sys.stdout.writelines(test_out.pop(key, []))
            elif act == "skip":
                print(f"SKIP {pkg} {test}")
                sys.stdout.writelines(test_out.pop(key, []))
    elif act in ("pass", "fail", "skip"):
        pkgs[act] += 1
        c = pkg_counts.get(pkg, {"pass": 0, "fail": 0, "skip": 0})
        elapsed = ev.get("Elapsed", 0.0)
        p_pass, p_fail, p_skip = c["pass"], c["fail"], c["skip"]
        print(f"{act.upper():4s} {pkg} ({elapsed:.2f}s) [top-level: pass={p_pass} fail={p_fail} skip={p_skip}]")
        lines_pkg = pkg_out.pop(pkg, [])
        if act == "fail" or any("WARNING: DATA RACE" in l for l in lines_pkg):
            sys.stdout.writelines(lines_pkg)
        if act == "fail":
            for k in sorted(k for k in started if k[0] == pkg):
                started.discard(k)
                interrupted.add(k)
                print(f"INTERRUPTED {k[0]} {k[1]}")
                sys.stdout.writelines(test_out.pop(k, []))
            for k in sorted(k for k in list(test_out) if k[0] == pkg):
                sys.stdout.writelines(test_out.pop(k))
for k in sorted(started):
    interrupted.add(k)
    print(f"INTERRUPTED {k[0]} {k[1]}")
    sys.stdout.writelines(test_out.pop(k, []))
for p, lines_pkg in pkg_out.items():
    sys.stdout.writelines(lines_pkg)
t_int = sum(1 for _, t in interrupted if "/" not in t)
a_int = len(interrupted)
t_comp = top["pass"] + top["fail"] + top["skip"]
a_comp = all_t["pass"] + all_t["fail"] + all_t["skip"]
tp, tf, ts = top["pass"], top["fail"], top["skip"]
ap, af, as_ = all_t["pass"], all_t["fail"], all_t["skip"]
pp, pf, ps = pkgs["pass"], pkgs["fail"], pkgs["skip"]
print(f"Go test summary (top-level): completed={t_comp} passed={tp} failed={tf} skipped={ts} interrupted={t_int}")
print(f"Go test summary (all incl. subtests): completed={a_comp} passed={ap} failed={af} skipped={as_} interrupted={a_int}")
print(f"Go test packages: passed={pp} failed={pf} skipped={ps} build_failed={build_failed}")
