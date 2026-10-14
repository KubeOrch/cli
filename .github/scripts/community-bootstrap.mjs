import fs from "node:fs";
import crypto from "node:crypto";

const [api, browserScript] = process.argv.slice(2);
const base = new URL(api);
if (
  !["localhost", "127.0.0.1"].includes(base.hostname) ||
  base.protocol !== "http:" ||
  base.username ||
  base.password
) {
  throw new Error(
    "Community smoke bootstrap requires its own loopback Core fixture",
  );
}
const credentials = {
  email: `smoke-${crypto.randomBytes(8).toString("hex")}@example.test`,
  password: crypto.randomBytes(24).toString("base64url"),
  name: "Community Smoke Admin",
};
async function post(route, body) {
  const response = await fetch(`${api}/${route}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(15000),
  });
  if (!response.ok)
    throw new Error(
      `Smoke bootstrap ${route} returned HTTP ${response.status}`,
    );
  const result = await response.json();
  if (result.user?.role !== "admin")
    throw new Error("Smoke database was not a fresh administrator fixture");
}
await post("auth/register", credentials);
await post("auth/login", credentials);
// This file stays in the disposable fixture. CLI code output is discarded;
// Playwright request evidence contains URLs/statuses only, never the credentials.
fs.writeFileSync(
  browserScript,
  `async (page) => {
  await page.getByRole('textbox', {name: 'Email', exact: true}).fill(${JSON.stringify(credentials.email)});
  await page.getByRole('textbox', {name: 'Enter your password', exact: true}).fill(${JSON.stringify(credentials.password)});
  await page.getByRole('button', {name: 'Sign in', exact: true}).click();
  await page.waitForURL('**/dashboard', {timeout: 30000});
  if (await page.evaluate(() => window.__KUBEORCH_RUNTIME_CONFIG__.apiUrl) !== ${JSON.stringify(api)}) throw new Error('Incorrect UI runtime API URL');
}`,
  { mode: 0o600 },
);
console.log("Fresh HTTP administrator signup and password login passed.");
