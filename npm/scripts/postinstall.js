#!/usr/bin/env node

const crypto = require("crypto");
const fs = require("fs");
const https = require("https");
const os = require("os");
const path = require("path");

const REPO = "KubeOrch/cli";
const MAX_REDIRECTS = 5;
const MIN_BINARY_SIZE = 1000;

function getPlatform(platform = os.platform(), arch = os.arch()) {
  const platformMap = {
    darwin: "darwin",
    linux: "linux",
    win32: "windows",
  };
  const archMap = {
    x64: "amd64",
    arm64: "arm64",
  };

  const mappedPlatform = platformMap[platform];
  const mappedArch = archMap[arch];
  if (!mappedPlatform || !mappedArch) {
    throw new Error(`Unsupported platform: ${platform}-${arch}`);
  }
  return { platform: mappedPlatform, arch: mappedArch };
}

function getBinaryName(platform, arch) {
  const extension = platform === "windows" ? ".exe" : "";
  return `orchcli_${platform}_${arch}${extension}`;
}

function parseChecksums(content) {
  const checksums = new Map();
  for (const line of content.split(/\r?\n/)) {
    if (!line.trim()) continue;
    const match = line
      .trim()
      .match(
        /^([a-fA-F0-9]{64})\s+\*?(orchcli_(?:linux|darwin)_(?:amd64|arm64)|orchcli_windows_(?:amd64|arm64)\.exe)$/,
      );
    if (!match || checksums.has(match[2]))
      throw new Error("Malformed or duplicate release checksum entry");
    checksums.set(match[2], match[1].toLowerCase());
  }
  return checksums;
}

function sha256File(filename) {
  const info = fs.lstatSync(filename);
  if (!info.isFile() || info.isSymbolicLink() || info.size > 128 * 1024 * 1024)
    throw new Error("Installer binary must be a bounded regular file");
  const hash = crypto.createHash("sha256");
  const file = fs.openSync(filename, "r");
  try {
    const buffer = Buffer.alloc(64 * 1024);
    let length;
    while ((length = fs.readSync(file, buffer, 0, buffer.length, null)) > 0)
      hash.update(buffer.subarray(0, length));
  } finally {
    fs.closeSync(file);
  }
  return hash.digest("hex");
}

function verifyChecksum(filename, binaryName, checksums) {
  const expected = checksums.get(binaryName);
  if (!expected) {
    throw new Error(`checksums.txt does not contain ${binaryName}`);
  }
  const actual = sha256File(filename);
  if (actual !== expected) {
    throw new Error(
      `Checksum mismatch for ${binaryName}: expected ${expected}, received ${actual}`,
    );
  }
  return actual;
}

function createDownloader(options = {}) {
  const hosts = new Set([
    "github.com",
    "objects.githubusercontent.com",
    "release-assets.githubusercontent.com",
    "github-releases.githubusercontent.com",
  ]);
  const fixtureOrigins = new Set(options.allowedOrigins || []);
  function validate(url) {
    const parsed = new URL(url);
    if (
      parsed.protocol !== "https:" ||
      parsed.username ||
      parsed.password ||
      parsed.hash
    )
      throw new Error("Untrusted installer download destination");
    if (!fixtureOrigins.has(parsed.origin)) {
      if (!hosts.has(parsed.hostname) || parsed.port)
        throw new Error("Untrusted installer download destination");
      if (
        parsed.hostname === "github.com" &&
        !parsed.pathname.startsWith("/KubeOrch/cli/releases/download/")
      )
        throw new Error("Untrusted installer release path");
    }
    return parsed;
  }
  async function response(url, signal, redirects = 0) {
    if (redirects > MAX_REDIRECTS)
      throw new Error("Installer redirect limit exceeded");
    const parsed = validate(url);
    const incoming = await new Promise((resolve, reject) => {
      const req = https.get(
        parsed,
        {
          agent: options.agent,
          signal,
          headers: { "User-Agent": "kubeorch-cli-npm-installer" },
        },
        resolve,
      );
      req.on("error", () =>
        reject(
          new Error(
            signal.aborted
              ? "Installer download deadline exceeded"
              : "Installer HTTPS request failed",
          ),
        ),
      );
    });
    if ([301, 302, 303, 307, 308].includes(incoming.statusCode)) {
      const location = incoming.headers.location;
      incoming.destroy();
      if (!location) throw new Error("Installer redirect has no destination");
      return response(new URL(location, parsed).href, signal, redirects + 1);
    }
    if (incoming.statusCode !== 200) {
      incoming.destroy();
      throw new Error(
        `Installer download returned HTTP ${incoming.statusCode}`,
      );
    }
    return incoming;
  }
  async function consume(url, limit, destination) {
    const signal = AbortSignal.timeout(options.timeoutMs || 30000);
    const incoming = await response(url, signal);
    const declared = Number(incoming.headers["content-length"]);
    if (Number.isFinite(declared) && declared > limit) {
      incoming.destroy();
      throw new Error("Installer download exceeded size limit");
    }
    const chunks = [];
    let total = 0;
    let file;
    try {
      if (destination) file = fs.openSync(destination, "wx", 0o700);
      for await (const chunk of incoming) {
        total += chunk.length;
        if (total > limit)
          throw new Error("Installer download exceeded size limit");
        if (file !== undefined) fs.writeSync(file, chunk);
        else chunks.push(chunk);
      }
      if (!incoming.complete)
        throw new Error("Installer download was interrupted");
      return destination ? undefined : Buffer.concat(chunks).toString("utf8");
    } catch (error) {
      incoming.destroy();
      if (signal.aborted)
        throw new Error("Installer download deadline exceeded");
      if (/size limit|interrupted/.test(error.message)) throw error;
      throw new Error("Installer download failed");
    } finally {
      if (file !== undefined) fs.closeSync(file);
    }
  }
  return {
    downloadText: (url) => consume(url, 1024 * 1024),
    downloadFile: (url, destination) =>
      consume(url, 128 * 1024 * 1024, destination),
  };
}

const { downloadText, downloadFile } = createDownloader();

function replaceFile(temporaryPath, destination) {
  if (fs.existsSync(destination) && !fs.lstatSync(destination).isFile())
    throw new Error("Installer destination must be a regular file");
  try {
    fs.renameSync(temporaryPath, destination);
    return;
  } catch (error) {
    if (
      !["EEXIST", "EPERM", "EACCES"].includes(error.code) ||
      !fs.existsSync(destination)
    )
      throw error;
  }
  // A private, randomly named directory contains this attempt's backup only.
  const backupPath = path.join(path.dirname(temporaryPath), "previous");
  fs.renameSync(destination, backupPath);
  try {
    fs.renameSync(temporaryPath, destination);
  } catch (error) {
    try {
      fs.renameSync(backupPath, destination);
    } catch {
      const recovery = new Error(
        `Installer could not restore the previous executable; recover it from ${backupPath}`,
      );
      recovery.retainInstallerBackup = true;
      throw recovery;
    }
    throw error;
  }
}

async function install(options = {}) {
  const version = options.version || require("../../package.json").version;
  if (!/^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$/.test(version))
    throw new Error("Invalid installer release version");
  const detected = options.detected || getPlatform();
  const binaryName = getBinaryName(detected.platform, detected.arch);
  const extension = detected.platform === "windows" ? ".exe" : "";
  const binDir = options.binDir || path.join(__dirname, "..", "bin");
  const binPath = path.join(binDir, `orchcli-bin${extension}`);

  const releaseBaseUrl =
    options.releaseBaseUrl ||
    `https://github.com/${REPO}/releases/download/v${version}`;
  const fetchText = options.downloadText || downloadText;
  const fetchFile = options.downloadFile || downloadFile;

  fs.mkdirSync(binDir, { recursive: true });
  if (
    !fs.lstatSync(binDir).isDirectory() ||
    fs.lstatSync(binDir).isSymbolicLink()
  )
    throw new Error("Installer directory must be a real directory");
  const temporaryDirectory = fs.mkdtempSync(
    path.join(binDir, ".orchcli-install-"),
  );
  const temporaryPath = path.join(temporaryDirectory, "download");
  let retainInstallerBackup = false;

  try {
    console.log(
      `Verifying OrchCLI v${version} for ${detected.platform}/${detected.arch}...`,
    );
    const checksums = parseChecksums(
      await fetchText(`${releaseBaseUrl}/checksums.txt`),
    );

    let existing;
    try {
      existing = fs.lstatSync(binPath);
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
    }
    if (existing) {
      if (
        !fs.lstatSync(binPath).isFile() ||
        fs.lstatSync(binPath).isSymbolicLink()
      )
        throw new Error("Installer destination must be a regular file");
      try {
        verifyChecksum(binPath, binaryName, checksums);
        console.log(`OrchCLI v${version} is already installed and verified.`);
        return { binaryName, binPath };
      } catch {
        // Replace an incomplete or stale binary only after its replacement verifies.
      }
    }

    await fetchFile(`${releaseBaseUrl}/${binaryName}`, temporaryPath);
    const size = fs.statSync(temporaryPath).size;
    if (size < MIN_BINARY_SIZE) {
      throw new Error(
        `Downloaded ${binaryName} is unexpectedly small (${size} bytes)`,
      );
    }
    verifyChecksum(temporaryPath, binaryName, checksums);

    if (detected.platform !== "windows") {
      fs.chmodSync(temporaryPath, 0o755);
    }
    replaceFile(temporaryPath, binPath);
    console.log(
      `OrchCLI v${version} installed with a verified SHA256 checksum.`,
    );
    return { binaryName, binPath };
  } catch (error) {
    retainInstallerBackup = error.retainInstallerBackup === true;
    throw new Error(
      `Unable to install the published OrchCLI v${version} binary for ` +
        `${detected.platform}/${detected.arch}: ${error.message}`,
    );
  } finally {
    if (!retainInstallerBackup)
      fs.rmSync(temporaryDirectory, { recursive: true, force: true });
  }
}

if (require.main === module) {
  install().catch((error) => {
    console.error(error.message);
    console.error(`Release assets: https://github.com/${REPO}/releases`);
    process.exit(1);
  });
}

module.exports = {
  createDownloader,
  getBinaryName,
  getPlatform,
  install,
  parseChecksums,
  sha256File,
  verifyChecksum,
};
