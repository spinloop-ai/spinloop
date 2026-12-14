package workspace

import (
	"errors"
	"strings"
)

// The session side of the agentcore mirror: the microVM image carries no
// guarantee of tar, so the pack and unpack are written twice more — once
// for python3 and once for node, the runtimes a harness container is
// built from — against the same wire format tarGz/untarGz speak here.
// The launcher probes the session once and commands are built for
// whichever tool stands: tar if the image has it, else python3, else
// node; an image with none fails the item naming the three.
//
// The scripts take their arguments through the environment —
// SPINLOOP_WORKSPACE_TARBALL, SPINLOOP_WORKSPACE_DIR, SPINLOOP_WORKSPACE_ROOT, SPINLOOP_WORKSPACE_OUT
// and SPINLOOP_WORKSPACE_EXCLUDES (excludes, unit-separated) — so one shape of shell
// quoting serves both runtimes. They carry no single quote, which is what
// lets the caller wrap one whole in it.

// ToolProbe is the session command that answers how the mirror should
// pack: the first of tar, python3, node the image carries, printed alone;
// nothing when it carries none.
const ToolProbe = `for t in tar python3 node; do command -v $t >/dev/null 2>&1 && { echo $t; break; }; done`

// ErrNoSessionPacker is the probe's refusal: an image that packs nothing
// syncs nothing, and the fix belongs to the harness image.
var ErrNoSessionPacker = errors.New(
	"the session image carries none of tar, python3 or node: the workspace mirror needs one of them — install one in the harness image")

// SelectSessionTool reads the probe's answer into the tool the mirror
// commands will speak.
func SelectSessionTool(probeOutput string) (string, error) {
	switch tool := strings.Fields(probeOutput); {
	case len(tool) > 0 && tool[0] == "tar":
		return "tar", nil
	case len(tool) > 0 && tool[0] == "python3":
		return "python3", nil
	case len(tool) > 0 && tool[0] == "node":
		return "node", nil
	}
	return "", ErrNoSessionPacker
}

// SessionUnpackScript is the script the session runs to unpack
// SPINLOOP_WORKSPACE_TARBALL into SPINLOOP_WORKSPACE_DIR; empty for a tool with no
// script, which the caller has already ruled out.
func SessionUnpackScript(tool string) string {
	switch tool {
	case "python3":
		return pythonUnpack
	case "node":
		return nodeUnpack
	}
	return ""
}

// SessionPackScript is the script the session runs to pack
// SPINLOOP_WORKSPACE_ROOT into SPINLOOP_WORKSPACE_OUT as one gzipped tar, omitting the
// SPINLOOP_WORKSPACE_EXCLUDES patterns exactly the way the host's walk omits them:
// each pattern matches a path element, so "node_modules" omits the tree
// at any depth.
func SessionPackScript(tool string) string {
	switch tool {
	case "python3":
		return pythonPack
	case "node":
		return nodePack
	}
	return ""
}

const pythonUnpack = `import os, tarfile
tb = os.environ["SPINLOOP_WORKSPACE_TARBALL"]
d = os.environ["SPINLOOP_WORKSPACE_DIR"]
a = tarfile.open(tb, "r:gz")
try:
    a.extractall(d, filter="data")
except TypeError:
    a.extractall(d)`

const pythonPack = `import os, tarfile, fnmatch
root = os.environ["SPINLOOP_WORKSPACE_ROOT"]
out = os.environ["SPINLOOP_WORKSPACE_OUT"]
pats = [p for p in os.environ.get("SPINLOOP_WORKSPACE_EXCLUDES", "").split("\x1f") if p]
def skip(name):
    return any(fnmatch.fnmatchcase(name, p) for p in pats)
t = tarfile.open(out, "w:gz")
for dp, dns, fns in os.walk(root):
    dns[:] = sorted(dn for dn in dns if not skip(dn))
    for name in sorted(dns) + sorted(fns):
        full = os.path.join(dp, name)
        rel = os.path.relpath(full, root).replace(os.sep, "/")
        if os.path.islink(full):
            ti = tarfile.TarInfo(rel)
            ti.type = tarfile.SYMTYPE
            ti.linkname = os.readlink(full)
            t.addfile(ti)
        elif os.path.isdir(full):
            ti = tarfile.TarInfo(rel + "/")
            ti.type = tarfile.DIRTYPE
            t.addfile(ti)
        elif os.path.isfile(full):
            t.add(full, arcname=rel)
t.close()`

// nodePack is a ustar writer over the same tree: names, modes, symlink
// targets and directory entries, gzipped whole. A path past what a bare
// name field holds rides the ustar prefix field exactly as the host's own
// writer splits it; only a path too deep even to split is a fault.
const nodePack = `const fs = require("fs"), zlib = require("zlib"), path = require("path");
const root = process.env.SPINLOOP_WORKSPACE_ROOT, out = process.env.SPINLOOP_WORKSPACE_OUT;
const pats = (process.env.SPINLOOP_WORKSPACE_EXCLUDES || "").split("\x1f").filter(Boolean)
  .map(p => new RegExp("^" + p.replace(/[.+^${}()|[\]\\]/g, "\\$&").replace(/\*/g, "[^/]*").replace(/\?/g, "[^/]") + "$"));
const skip = name => pats.some(rx => rx.test(name));
function header(name, mode, size, type, mtime, link) {
  const b = Buffer.alloc(512);
  let n = name, prefix = "";
  if (n.length > 100) {
    const i = n.lastIndexOf("/", 99);
    if (i < 0 || n.length - i - 1 > 100 || i > 155) throw new Error("path too long for ustar: " + name);
    prefix = n.slice(0, i); n = n.slice(i + 1);
  }
  b.write(n, 0, "utf8");
  if (prefix) b.write(prefix, 345, "utf8");
  b.write((mode & 0o7777).toString(8).padStart(7, "0") + "\0", 100);
  b.write("0000000\0000000", 108);
  b.write(size.toString(8).padStart(11, "0") + "\0", 124);
  b.write(Math.floor(mtime).toString(8).padStart(11, "0") + "\0", 136);
  b.write("        ", 148);
  b.write(type, 156);
  if (link) b.write(link, 157, "utf8");
  b.write("ustar\0", 257); b.write("00", 263);
  let sum = 0; for (const c of b) sum += c;
  b.write(sum.toString(8).padStart(6, "0") + "\0 ", 148);
  return b;
}
function walk(dir, base, list) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true }).sort((a, b) => a.name < b.name ? -1 : 1)) {
    const rel = base ? base + "/" + e.name : e.name;
    if (skip(e.name)) continue;
    const full = path.join(dir, e.name), st = fs.lstatSync(full);
    if (st.isSymbolicLink()) list.push({ rel, mode: st.mode, mtime: st.mtimeMs, type: "2", link: fs.readlinkSync(full) });
    else if (st.isDirectory()) { list.push({ rel: rel + "/", mode: st.mode, mtime: st.mtimeMs, type: "5" }); walk(full, rel, list); }
    else if (st.isFile()) list.push({ rel, mode: st.mode, mtime: st.mtimeMs, type: "0", data: fs.readFileSync(full) });
  }
}
const list = []; walk(root, "", list);
const chunks = [];
for (const e of list) {
  const size = e.data ? e.data.length : 0;
  chunks.push(header(e.rel, e.mode, size, e.type, e.mtime, e.link));
  if (e.data) {
    chunks.push(e.data);
    const pad = (512 - (size % 512)) % 512;
    if (pad) chunks.push(Buffer.alloc(pad));
  }
}
chunks.push(Buffer.alloc(1024));
fs.writeFileSync(out, zlib.gzipSync(Buffer.concat(chunks)));`

// nodeUnpack reads back what any of the three packers wrote: ustar
// entries, pax path extensions and the GNU long-name block, keeping
// regular files, directories and symlink targets. Everything else the
// archive holds is not work and is left on the floor.
const nodeUnpack = `const fs = require("fs"), zlib = require("zlib"), path = require("path");
const tb = process.env.SPINLOOP_WORKSPACE_TARBALL, dest = process.env.SPINLOOP_WORKSPACE_DIR;
const buf = zlib.gunzipSync(fs.readFileSync(tb));
fs.mkdirSync(dest, { recursive: true });
let off = 0, pending = null;
const str = (h, a, l) => h.subarray(a, a + l).toString("utf8").replace(/\0[\s\S]*$/, "");
while (off + 512 <= buf.length) {
  const h = buf.subarray(off, off + 512); off += 512;
  if (h[0] === 0) break;
  let name = str(h, 0, 100);
  const prefix = str(h, 345, 155);
  if (prefix) name = prefix + "/" + name;
  const size = parseInt(str(h, 124, 12).trim() || "0", 8) || 0;
  const mode = parseInt(str(h, 100, 8), 8) || 0o644;
  const type = str(h, 156, 1);
  const link = str(h, 157, 100);
  const data = buf.subarray(off, off + size);
  off += Math.ceil(size / 512) * 512;
  if (type === "x") {
    for (const rec of data.toString("utf8").split("\n")) {
      const m = rec.match(/^\d+ path=(.*)$/);
      if (m) pending = m[1];
    }
    continue;
  }
  if (type === "g" || type === "K") continue;
  if (type === "L") { pending = data.toString("utf8").replace(/\0[\s\S]*$/, ""); continue; }
  if (pending) { name = pending; pending = null; }
  const p = path.join(dest, name);
  if (type === "5") { fs.mkdirSync(p, { recursive: true }); continue; }
  if (type === "2") {
    fs.mkdirSync(path.dirname(p), { recursive: true });
    try { fs.unlinkSync(p); } catch (e) {}
    fs.symlinkSync(link, p);
    continue;
  }
  if (type === "0" || type === "" || type === "7") {
    fs.mkdirSync(path.dirname(p), { recursive: true });
    fs.writeFileSync(p, data);
    fs.chmodSync(p, mode & 0o7777);
  }
}`
