const assert = require("assert");
const crypto = require("crypto");
const fs = require("fs");
const os = require("os");
const path = require("path");
const test = require("node:test");
const https = require("https");

const {
  getBinaryName,
  getPlatform,
  install,
  parseChecksums,
  verifyChecksum,
  createDownloader,
} = require("./postinstall");

test("maps supported npm platforms to release asset names", () => {
  assert.deepStrictEqual(getPlatform("linux", "x64"), {
    platform: "linux",
    arch: "amd64",
  });
  assert.deepStrictEqual(getPlatform("darwin", "arm64"), {
    platform: "darwin",
    arch: "arm64",
  });
  assert.strictEqual(getBinaryName("linux", "amd64"), "orchcli_linux_amd64");
  assert.strictEqual(
    getBinaryName("windows", "arm64"),
    "orchcli_windows_arm64.exe",
  );
});

test("rejects malformed, duplicate, and unsafe checksum filenames", () => {
  const digest = "a".repeat(64);
  for (const content of [
    `${digest}  orchcli_linux_amd64\n${digest}  orchcli_linux_amd64`,
    `${digest}  ../orchcli_linux_amd64`,
    `${digest}  ORCHCLI_LINUX_AMD64`,
    `not-a-hash  orchcli_linux_amd64`,
  ])
    assert.throws(() => parseChecksums(content), /Malformed or duplicate/);
});

test("actual HTTPS installer verifies downloads and preserves the binary on transport failures", async (t) => {
  const key = fs.readFileSync(
    path.join(__dirname, "fixtures/installer-test-key.pem"),
  );
  const cert = fs.readFileSync(
    path.join(__dirname, "fixtures/installer-test-cert.pem"),
  );
  const binary = Buffer.alloc(2048, 17);
  const digest = crypto.createHash("sha256").update(binary).digest("hex");
  const server = https.createServer({ key, cert }, (request, response) => {
    const route = request.url.split("/")[1];
    if (route === "redirect") {
      response.writeHead(302, { Location: "https://example.invalid/secret" });
      response.end();
      return;
    }
    if (route === "downgrade") {
      response.writeHead(302, { Location: "http://127.0.0.1/secret" });
      response.end();
      return;
    }
    if (route === "oversized") {
      response.writeHead(200, { "Content-Length": 134217729 });
      response.end();
      return;
    }
    if (route === "metadata-large") {
      response.end(Buffer.alloc(1048577));
      return;
    }
    if (route === "stall") {
      response.writeHead(200);
      response.write("a");
      const timer = setInterval(() => response.write("a"), 25);
      response.on("close", () => clearInterval(timer));
      return;
    }
    if (route === "interrupted") {
      response.writeHead(200, { "Content-Length": 2048 });
      response.write("a");
      setImmediate(() => response.destroy());
      return;
    }
    if (request.url.endsWith("/checksums.txt")) {
      response.end(`${digest}  orchcli_linux_amd64\n`);
      return;
    }
    response.end(route === "corrupt" ? Buffer.alloc(2048, 5) : binary);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const origin = `https://127.0.0.1:${server.address().port}`;
  const agent = new https.Agent({ ca: cert });
  const downloader = createDownloader({
    allowedOrigins: [origin],
    agent,
    timeoutMs: 250,
  });
  const directory = fs.mkdtempSync(
    path.join(os.tmpdir(), "orchcli-https-fixture-"),
  );
  t.after(() => {
    agent.destroy();
    server.closeAllConnections();
    server.close();
    fs.rmSync(directory, { recursive: true, force: true });
  });

  const result = await install({
    version: "9.9.9",
    detected: { platform: "linux", arch: "amd64" },
    binDir: directory,
    releaseBaseUrl: `${origin}/valid`,
    ...downloader,
  });
  assert.deepStrictEqual(fs.readFileSync(result.binPath), binary);
  for (const route of [
    "corrupt",
    "redirect",
    "downgrade",
    "oversized",
    "metadata-large",
    "stall",
    "interrupted",
  ]) {
    // A stale binary must survive every failure; it cannot bypass the download.
    const original = Buffer.alloc(2048, 33);
    fs.writeFileSync(result.binPath, original);
    await assert.rejects(
      install({
        version: "9.9.9",
        detected: { platform: "linux", arch: "amd64" },
        binDir: directory,
        releaseBaseUrl: `${origin}/${route}`,
        ...downloader,
      }),
    );
    assert.deepStrictEqual(
      fs.readFileSync(result.binPath),
      original,
      `${route} replaced the previous binary`,
    );
    assert.deepStrictEqual(
      fs.readdirSync(directory),
      ["orchcli-bin"],
      `${route} left an incomplete download`,
    );
  }
  await assert.rejects(
    downloader.downloadText(`${origin.replace("https:", "http:")}/valid`),
    /Untrusted/,
  );
  await assert.rejects(
    downloader.downloadText(
      `https://credential@127.0.0.1:${server.address().port}/valid`,
    ),
    /Untrusted/,
  );
});

test("rejects unsupported platforms and architectures", () => {
  assert.throws(() => getPlatform("freebsd", "x64"), /Unsupported platform/);
  assert.throws(() => getPlatform("linux", "ppc64"), /Unsupported platform/);
});

test("refuses existing nonregular installer destinations before trusting a checksum", async () => {
  const binDir = fs.mkdtempSync(path.join(os.tmpdir(), "orchcli-nonregular-"));
  const destination = path.join(binDir, "orchcli-bin");
  fs.mkdirSync(destination);
  try {
    await assert.rejects(
      install({
        version: "9.9.9",
        detected: { platform: "linux", arch: "amd64" },
        binDir,
        downloadText: async () => `${"a".repeat(64)}  orchcli_linux_amd64\n`,
      }),
      /regular file/,
    );
    assert.ok(fs.lstatSync(destination).isDirectory());
  } finally {
    fs.rmSync(binDir, { recursive: true, force: true });
  }
});

test("parses GNU and BSD checksum formats", () => {
  const first = "a".repeat(64);
  const second = "b".repeat(64);
  const parsed = parseChecksums(
    `${first}  orchcli_linux_amd64\n${second} *orchcli_darwin_arm64\r\n`,
  );
  assert.strictEqual(parsed.get("orchcli_linux_amd64"), first);
  assert.strictEqual(parsed.get("orchcli_darwin_arm64"), second);
});

test("verifies the selected release asset checksum", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "orchcli-checksum-"));
  const binary = path.join(dir, "orchcli");
  fs.writeFileSync(binary, "verified bytes");
  const digest = crypto
    .createHash("sha256")
    .update("verified bytes")
    .digest("hex");
  const checksums = new Map([["orchcli_linux_amd64", digest]]);

  assert.strictEqual(
    verifyChecksum(binary, "orchcli_linux_amd64", checksums),
    digest,
  );
  assert.throws(
    () => verifyChecksum(binary, "orchcli_darwin_arm64", checksums),
    /does not contain/,
  );
  fs.rmSync(dir, { recursive: true, force: true });
});

test("installs only a binary matching the published checksum", async () => {
  const binDir = fs.mkdtempSync(path.join(os.tmpdir(), "orchcli-install-"));
  const bytes = Buffer.alloc(2048, 7);
  const digest = crypto.createHash("sha256").update(bytes).digest("hex");

  const result = await install({
    version: "9.9.9",
    detected: { platform: "linux", arch: "amd64" },
    binDir,
    downloadText: async () => `${digest}  orchcli_linux_amd64\n`,
    downloadFile: async (_url, destination) =>
      fs.writeFileSync(destination, bytes),
  });

  assert.strictEqual(result.binaryName, "orchcli_linux_amd64");
  assert.deepStrictEqual(fs.readFileSync(result.binPath), bytes);
  fs.rmSync(binDir, { recursive: true, force: true });
});

test("removes a corrupt download and preserves an existing binary", async () => {
  const binDir = fs.mkdtempSync(path.join(os.tmpdir(), "orchcli-corrupt-"));
  const binPath = path.join(binDir, "orchcli-bin");
  const existing = Buffer.alloc(2048, 3);
  const expected = Buffer.alloc(2048, 4);
  const digest = crypto.createHash("sha256").update(expected).digest("hex");
  fs.writeFileSync(binPath, existing);

  await assert.rejects(
    install({
      version: "9.9.9",
      detected: { platform: "linux", arch: "amd64" },
      binDir,
      downloadText: async () => `${digest}  orchcli_linux_amd64\n`,
      downloadFile: async (_url, destination) =>
        fs.writeFileSync(destination, Buffer.alloc(2048, 5)),
    }),
    /Checksum mismatch/,
  );

  assert.deepStrictEqual(fs.readFileSync(binPath), existing);
  assert.strictEqual(
    fs.existsSync(`${binPath}.download-${process.pid}`),
    false,
  );
  fs.rmSync(binDir, { recursive: true, force: true });
});

test("retains a recoverable previous executable when both installation and rollback fail", async () => {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), "orchcli-rollback-"));
  const destination = path.join(directory, "orchcli-bin");
  const previous = Buffer.alloc(2048, 3);
  const candidate = Buffer.alloc(2048, 4);
  const digest = crypto.createHash("sha256").update(candidate).digest("hex");
  fs.writeFileSync(destination, previous);
  const rename = fs.renameSync;
  fs.renameSync = (source, target) => {
    if (target === destination) {
      const failure = new Error("Simulated replacement failure");
      failure.code = "EACCES";
      throw failure;
    }
    return rename(source, target);
  };
  try {
    await assert.rejects(
      install({
        version: "9.9.9",
        detected: { platform: "linux", arch: "amd64" },
        binDir: directory,
        downloadText: async () => `${digest}  orchcli_linux_amd64\n`,
        downloadFile: async (_url, file) => fs.writeFileSync(file, candidate),
      }),
      /recover it from/,
    );
    const staging = fs
      .readdirSync(directory)
      .find((name) => name.startsWith(".orchcli-install-"));
    assert.ok(staging, "failed rollback deleted the recovery directory");
    assert.deepStrictEqual(
      fs.readFileSync(path.join(directory, staging, "previous")),
      previous,
    );
  } finally {
    fs.renameSync = rename;
    fs.rmSync(directory, { recursive: true, force: true });
  }
});
