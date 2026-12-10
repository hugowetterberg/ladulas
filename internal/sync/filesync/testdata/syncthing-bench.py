#!/usr/bin/env python3
"""Time Syncthing moving N small files between two local instances."""
import json, os, shutil, subprocess, sys, time, urllib.request
import xml.etree.ElementTree as ET

n, size, base = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3]
shutil.rmtree(base, ignore_errors=True)
homes = {k: os.path.join(base, "home-" + k) for k in "ab"}
trees = {k: os.path.join(base, "tree-" + k) for k in "ab"}
ports = {"a": (22101, 8501), "b": (22102, 8502)}
ids = {}
for k in "ab":
    os.makedirs(homes[k]); os.makedirs(trees[k])
    subprocess.run(["syncthing", "generate", "--home", homes[k], "--no-port-probing"],
                   check=True, capture_output=True)
    ids[k] = subprocess.run(["syncthing", "device-id", "--home", homes[k]],
                            check=True, capture_output=True, text=True).stdout.strip()

for i in range(n):
    d = os.path.join(trees["a"], "proj", "d%02d" % (i % 50))
    os.makedirs(d, exist_ok=True)
    with open(os.path.join(d, "f%05d.txt" % i), "wb") as f:
        f.write(bytes((i * 31 + j * 7) % 256 for j in range(size)))

keys = {}
for k in "ab":
    path = os.path.join(homes[k], "config.xml")
    tree = ET.parse(path); root = tree.getroot()
    for el in root.findall("folder") + root.findall("device"):
        root.remove(el)
    gui = root.find("gui")
    gui.find("address").text = "127.0.0.1:%d" % ports[k][1]
    keys[k] = gui.find("apikey").text
    opts = root.find("options")
    for el in opts.findall("listenAddress"):
        opts.remove(el)
    ET.SubElement(opts, "listenAddress").text = "tcp://127.0.0.1:%d" % ports[k][0]
    for name, val in [("globalAnnounceEnabled", "false"), ("localAnnounceEnabled", "false"),
                      ("relaysEnabled", "false"), ("natEnabled", "false"),
                      ("urAccepted", "-1"), ("crashReportingEnabled", "false"),
                      ("startBrowser", "false"), ("autoUpgradeIntervalH", "0")]:
        el = opts.find(name)
        if el is None:
            el = ET.SubElement(opts, name)
        el.text = val
    for o in "ab":
        dev = ET.SubElement(root, "device", id=ids[o], name=o, compression="never")
        ET.SubElement(dev, "address").text = "tcp://127.0.0.1:%d" % ports[o][0]
    folder = ET.SubElement(root, "folder", id="bench", label="bench", path=trees[k],
                           type="sendreceive", rescanIntervalS="3600",
                           fsWatcherEnabled="false")
    for o in "ab":
        ET.SubElement(folder, "device", id=ids[o])
    tree.write(path)

def api(k, path):
    req = urllib.request.Request("http://127.0.0.1:%d%s" % (ports[k][1], path),
                                 headers={"X-API-Key": keys[k]})
    with urllib.request.urlopen(req, timeout=5) as r:
        return json.load(r)

def start(k):
    log = open(os.path.join(base, k + ".log"), "w")
    return subprocess.Popen(["syncthing", "serve", "--home", homes[k], "--no-browser"],
                            stdout=log, stderr=subprocess.STDOUT)

def wait(what, cond, timeout=600):
    end = time.time() + timeout
    while time.time() < end:
        try:
            if cond():
                return
        except Exception:
            pass
        time.sleep(0.02)
    raise SystemExit("timed out waiting for " + what)

procs = [start("a")]
try:
    def scanned():
        s = api("a", "/rest/db/status?folder=bench")
        return s["state"] == "idle" and s["localFiles"] == n
    wait("a to scan", scanned)
    t0 = time.time()
    procs.append(start("b"))
    def count():
        return sum(len(fs) for _, _, fs in os.walk(os.path.join(trees["b"], "proj")))
    wait("files on b", lambda: count() >= n and not any(
        f.startswith(".syncthing") for _, _, fs in os.walk(trees["b"]) for f in fs))
    t1 = time.time()
    def done():
        s = api("b", "/rest/db/status?folder=bench")
        return s["state"] == "idle" and s["needFiles"] == 0 and s["localFiles"] == n
    wait("b idle", done)
    t2 = time.time()
    print("syncthing %s: %d files of %d bytes" % (
        subprocess.run(["syncthing", "--version"], capture_output=True, text=True).stdout.split()[1], n, size))
    print("  all files in place: %.2fs (%.0f files/s)" % (t1 - t0, n / (t1 - t0)))
    print("  folder idle/synced: %.2fs (%.0f files/s)" % (t2 - t0, n / (t2 - t0)))
finally:
    for p in procs:
        p.terminate()
    for p in procs:
        p.wait()
    shutil.rmtree(base, ignore_errors=True)
