// End-to-end journeys from the investigation (§6.4, §14 UX row), run against
// the real binary with the embedded web app. Run: npm --prefix web run e2e
import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Locator, type Page } from "@playwright/test";
import { createHmac } from "node:crypto";
import {
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { deflateSync } from "node:zlib";
import { bootstrapCode, dataDirectory, repositoryRoot } from "./support";
import { PAGE_SIZE } from "../src/constants/limits";

const capturesDirectory = path.join(
  repositoryRoot,
  "tests",
  "visual",
  "captures",
);
const storageState = path.join(dataDirectory, "storage-state.json");
const USERNAME = "e2eadmin";
const PASSWORD = "e2e only passphrase 2026";
const TOTP_PERIOD_SECONDS = 30;
const TOTP_DIGITS = 6;
const TOTP_TEST_TIMEOUT_MS = 90_000;
let totpSecret = "";
let lastUsedStep = 0;

/** Returns a code for a time step not used before; Keeps rejects replays. */
async function freshTotp() {
  let step = Math.floor(Date.now() / 1000 / TOTP_PERIOD_SECONDS);
  while (step <= lastUsedStep) {
    await new Promise((resolve) => setTimeout(resolve, 1000));
    step = Math.floor(Date.now() / 1000 / TOTP_PERIOD_SECONDS);
  }
  lastUsedStep = step;
  return totp(totpSecret);
}

async function virtualPasskey(page: Page) {
  const authenticatorOptions = {
    protocol: "ctap2" as const,
    transport: "internal" as const,
    hasResidentKey: true,
    hasUserVerification: true,
    isUserVerified: true,
    automaticPresenceSimulation: true,
  };
  const client = await page.context().newCDPSession(page);
  await client.send("WebAuthn.enable");
  const { authenticatorId } = await client.send(
    "WebAuthn.addVirtualAuthenticator",
    { options: authenticatorOptions },
  );
  return { client, authenticatorId, authenticatorOptions };
}

async function expectRemovalNeedsFactor(page: Page) {
  const session = await page.request.get("/api/v1/session");
  const { csrfToken, recentlyConfirmed, totpEnabled } = await session.json();
  expect(recentlyConfirmed && totpEnabled).toBe(true);
  const removal = await page.request.delete("/api/v1/account/totp", {
    headers: {
      Origin: new URL(session.url()).origin,
      "X-CSRF-Token": csrfToken,
    },
    data: {},
  });
  expect(removal.status()).toBe(400);
  expect((await removal.json()).code).toBe("invalid_code");
}

test.describe.configure({ mode: "serial" });

// Every journey also proves the page works within its Content-Security-Policy:
// the browser reports each blocked style, script or request on the console.
const policyViolations: string[] = [];
test.beforeEach(({ context }) => {
  policyViolations.length = 0;
  context.on("console", (message) => {
    if (message.text().includes("Content Security Policy")) {
      policyViolations.push(message.text());
    }
  });
});
test.afterEach(() => {
  expect(policyViolations).toEqual([]);
});

function base32Decode(text: string) {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  let bits = "";
  for (const character of text.replace(/=+$/, "").toUpperCase()) {
    bits += alphabet.indexOf(character).toString(2).padStart(5, "0");
  }
  const bytes = [];
  for (let index = 0; index + 8 <= bits.length; index += 8) {
    bytes.push(parseInt(bits.slice(index, index + 8), 2));
  }
  return Buffer.from(bytes);
}

function totp(secret: string, offsetSteps = 0) {
  const counter =
    Math.floor(Date.now() / 1000 / TOTP_PERIOD_SECONDS) + offsetSteps;
  const message = Buffer.alloc(8);
  message.writeBigUInt64BE(BigInt(counter));
  const digest = createHmac("sha1", base32Decode(secret))
    .update(message)
    .digest();
  const offset = digest[digest.length - 1] & 0xf;
  const value = (digest.readUInt32BE(offset) & 0x7fffffff) % 10 ** TOTP_DIGITS;
  return value.toString().padStart(TOTP_DIGITS, "0");
}

async function capture(page: Page, name: string) {
  mkdirSync(capturesDirectory, { recursive: true });
  await page.screenshot({
    path: path.join(capturesDirectory, `${name}.png`),
    fullPage: false,
  });
}

async function expectAccessible(page: Page, context: string) {
  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"])
    .analyze();
  const serious = results.violations.filter(
    (violation) =>
      violation.impact === "serious" || violation.impact === "critical",
  );
  expect(
    serious.map(
      (violation) =>
        `${context}: ${violation.id} — ${violation.nodes.map((node) => node.target.join(" ")).join(", ")}`,
    ),
  ).toEqual([]);
}

function action(page: Page, name: string | RegExp) {
  return page
    .getByRole("link", { name })
    .or(page.getByRole("button", { name }))
    .first();
}

function pngFile(name: string) {
  // 1×1 PNG; the server re-encodes previews from it.
  return {
    name,
    mimeType: "image/png",
    buffer: Buffer.from(
      "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8/5+hHgAHggJ/PchI7wAAAABJRU5ErkJggg==",
      "base64",
    ),
  };
}

test("claim the instance and see the empty home", async ({ page }) => {
  await page.goto("/");
  await expect(page).toHaveURL(/\/setup$/);
  await capture(page, "01-claim-dark");
  await expectAccessible(page, "claim");
  await page.getByLabel("Setup code").fill("WRONG-CODE-0000-0000");
  await page.getByLabel("Household name").fill("The E2E Home");
  await page.getByLabel("Username").fill(USERNAME);
  await page.getByLabel("Admin password").fill(PASSWORD);
  await page.getByLabel("Confirm password").fill(PASSWORD);
  await page.getByRole("button", { name: "Create admin" }).click();
  await expect(page.getByText(/setup code isn't right/i)).toBeVisible();
  await expect(page.getByLabel("Username")).toHaveValue(USERNAME);

  await page.getByLabel("Setup code").fill(bootstrapCode());
  await page.getByRole("button", { name: "Create admin" }).click();
  await expect(
    page.getByRole("heading", { name: "Add your first item" }),
  ).toBeVisible();
  await capture(page, "03-home-empty-dark");
  await expectAccessible(page, "home empty");
  await page.context().storageState({ path: storageState });
});

async function checkReplacementErrors(
  page: Page,
  submit: Locator,
  other: Locator,
  endpoint: string,
) {
  const replacement = page.getByLabel("New password", { exact: true });
  for (const [value, message] of [
    ["x".repeat(1025), /That password is too long/],
    ["🔑".repeat(9), /Use at least 10 characters/],
    ["🔑".repeat(256) + "x", /That password is too long/],
  ] as const) {
    await replacement.fill(value);
    await submit.click();
    await expect(replacement).toHaveAttribute("aria-invalid", "true");
    await expect(replacement).toHaveAccessibleDescription(message);
    await expect(page.getByText(message)).toBeVisible();
    await expect(other).not.toHaveAttribute("aria-invalid", "true");
  }

  // Simulate an older or newer server naming a field the form cannot show.
  const fallback = "Please review the replacement password.";
  await page.route(endpoint, (route) =>
    route.fulfill({
      status: 400,
      json: {
        code: "invalid_field",
        fields: { unknown: fallback },
        message: fallback,
      },
    }),
  );
  await replacement.fill("a valid test replacement");
  await submit.click();
  await expect(page.getByText(fallback)).toBeVisible();
  await expect(submit).toBeEnabled();
}

test("replacement password errors on host recovery", async ({ page }) => {
  await page.goto("/recover");
  const code = page.getByRole("textbox", {
    name: "Recovery code",
    exact: true,
  });
  await code.fill("unused synthetic code");
  await checkReplacementErrors(
    page,
    page.getByRole("button", { name: "Set password and sign in" }),
    code,
    "**/api/v1/recover",
  );
});

test.describe("signed in", () => {
  test.use({ storageState });

  test("replacement password errors on account change", async ({ page }) => {
    await page.goto("/account/account");
    await page.getByRole("button", { name: "Change", exact: true }).click();
    const dialog = page.getByRole("dialog", { name: "Change password" });
    const current = dialog.getByLabel("Current password", { exact: true });
    await current.fill(PASSWORD);
    await checkReplacementErrors(
      page,
      dialog.getByRole("button", { name: "Change password" }),
      current,
      "**/api/v1/account/password",
    );
  });

  test("Home shows the newest eight of nine and keeps the full count", async ({
    page,
  }) => {
    const empty = page.getByRole("heading", { name: "Add your first item" });
    const section = page.getByRole("region", { name: "Recently added" });
    await page.goto("/");
    await expect(empty).toBeVisible();
    await expect(section).toHaveCount(0);

    const session = await page.request.get("/api/v1/session");
    const headers = {
      Origin: new URL(session.url()).origin,
      "X-CSRF-Token": (await session.json()).csrfToken,
    };
    const created: { id: number; name: string }[] = [];
    try {
      for (let n = 1; n <= 9; n++) {
        const response = await page.request.post("/api/v1/items", {
          headers,
          data: { name: "Home fixture " + n },
        });
        await expect(response).toBeOK();
        created.push(await response.json());
      }
      const listing = page.waitForResponse((response) => {
        const url = new URL(response.url());
        return (
          url.pathname === "/api/v1/items" &&
          url.searchParams.get("limit") === "8" &&
          url.searchParams.get("sort") === "newest" &&
          response.ok()
        );
      });
      await page.reload();
      const result = await (await listing).json();
      expect(result.total).toBe(9);
      expect(result.nextCursor).toBeTruthy();
      await expect(empty).toHaveCount(0);
      await expect(section.getByRole("heading", { level: 3 })).toHaveText(
        created
          .slice(1)
          .reverse()
          .map((item) => item.name),
      );
      await section.getByRole("link", { name: "See all items" }).click();
      await expect(
        page.getByRole("link", { name: /^Home fixture / }),
      ).toHaveCount(9);
    } finally {
      // Leave the shared journey instance empty for the subsequent tests.
      for (const { id } of created) {
        await expect(
          await page.request.delete("/api/v1/items/" + id, { headers }),
        ).toBeOK();
        await expect(
          await page.request.delete("/api/v1/trash/" + id, { headers }),
        ).toBeOK();
      }
    }
    await page.goto("/");
    await expect(empty).toBeVisible();
  });
  test("room totals: whole home and room breakdown load independently", async ({
    page,
  }) => {
    const summary = page.getByLabel("Cost of items in rooms");
    const whole = page.getByText(/^Whole home /);
    let requests = 0;
    const totals = "**/api/v1/items/totals";
    const split = "**/api/v1/items/room-costs";
    await page.route(totals, (route) => {
      requests++;
      return route.fulfill({ json: { GBP: "114.49", EUR: "80.00" } });
    });
    await page.route(split, (route) =>
      route.fulfill({
        json: {
          rooms: {},
          allRooms: {
            totals: { GBP: "104.99", EUR: "80.00" },
            pricedItems: 4,
            unpricedItems: 1,
          },
          unassigned: {
            totals: { GBP: "9.50" },
            pricedItems: 1,
            unpricedItems: 0,
          },
        },
      }),
    );
    await page.goto("/organise/categories");
    await expect(
      page.getByRole("heading", { name: "Categories" }),
    ).toBeVisible();
    expect(requests).toBe(0);
    await page.goto("/organise/rooms");
    for (const view of ["Cards", "List", "Wide"]) {
      await page.getByRole("button", { name: view, exact: true }).click();
      await expect(whole).toHaveText("Whole home €80 + £114.49");
      await expect(summary).toContainText("All rooms €80 + £104.99");
      await expect(summary).toContainText("Not in a room £9.50");
      await expect(summary).toContainText("1 item without a price");
    }
    const fail = { status: 503, json: { message: "Unavailable" } };
    await page.route(totals, (route) => route.fulfill(fail), { times: 1 });
    await page.reload();
    await expect(page.getByText("Whole home total unavailable")).toBeVisible();
    await expect(summary).toContainText("All rooms €80 + £104.99");
    await page.getByRole("button", { name: "Try again" }).click();
    await expect(whole).toHaveText("Whole home €80 + £114.49");
    await page.route(split, (route) => route.fulfill(fail), { times: 1 });
    await page.reload();
    await expect(whole).toHaveText("Whole home €80 + £114.49");
    await expect(summary).toHaveCount(0);
    await page.unroute(totals);
    await page.unroute(split);
    await page.reload();
    await expect(whole).toHaveText("Whole home No prices yet");
  });
  for (const kind of ["incomplete", "complete", "export"]) {
    test(`download handoff: ${kind} survives cancelled confirmation`, async ({
      page,
    }) => {
      let prepared = 0;
      let confirmed = false;
      const transfers: string[] = [];
      page.on("download", (file) => transfers.push(file.url()));
      await page.route(
        "**/api/v1/" + (kind === "export" ? "exports" : "backups"),
        async (route) => {
          prepared++;
          const response = await route.fetch();
          const data = await response.json();
          if (kind === "incomplete") {
            data.complete = false;
            data.missingFiles = [
              {
                filename: "missing.pdf",
                copy: "original",
                items: [],
                problem: "missing",
              },
            ];
          }
          await route.fulfill({ response, json: data });
        },
      );
      await page.route("**/api/v1/account/reauthenticate", async (route) => {
        const response = await route.fetch();
        confirmed = response.ok();
        await route.fulfill({ response });
      });
      await page.route("**/api/v1/downloads/*/status", (route) =>
        confirmed
          ? route.continue()
          : route.fulfill({
              status: 403,
              json: {
                code: "reauthentication_required",
                message: "Confirm again",
              },
            }),
      );
      page.on("request", (request) => {
        if (
          ["fetch", "xhr"].includes(request.resourceType()) &&
          /\/downloads\/[^/]+$/.test(request.url())
        )
          transfers.push(request.resourceType());
      });
      await page.goto("/account/data");
      const dialog = page.getByRole("dialog");
      const button = (name: string) =>
        page.getByRole("button", { name, exact: true });
      if (kind === "export") {
        await button("Export").click();
        await button("Download").click();
      } else {
        await button("Back up now").click();
        await dialog
          .getByLabel("Passphrase", { exact: true })
          .fill("e2e backup passphrase");
        await dialog
          .getByLabel("Type the passphrase again")
          .fill("e2e backup passphrase");
        await button("Download backup").click();
        if (kind === "incomplete") {
          await expect(dialog.getByText(/missing.pdf/)).toBeVisible();
          await page.clock.install();
          await page.clock.fastForward(11 * 60 * 1000);
          await button("Download anyway").click();
        }
      }
      const prompt = page.getByRole("dialog", { name: "Confirm it's you" });
      await expect(prompt).toBeVisible();
      await prompt.getByRole("button", { name: "Cancel" }).click();
      await expect(prompt).toBeHidden();
      expect(transfers).toEqual([]);
      await button(
        kind === "incomplete" ? "Download anyway" : "Download",
      ).click();
      await prompt.getByLabel("Password", { exact: true }).fill(PASSWORD);
      const downloading = page.waitForEvent("download");
      await prompt
        .getByRole("button", { name: "Confirm", exact: true })
        .click();
      const file = await downloading;
      expect(await file.failure()).toBeNull();
      expect(statSync(await file.path()).size).toBeGreaterThan(0);
      expect(prepared).toBe(1);
      expect(file.url()).toMatch(/\/api\/v1\/downloads\/[^/]+$/);
      expect(transfers).toEqual([file.url()]);
      await expect(page).toHaveURL(/account\/data/);
    });
  }

  test("download handoff: backup expires during confirmation", async ({
    page,
  }) => {
    await page.goto("/account/data");
    let checks = 0;
    let preparations = 0;
    const files: string[] = [];
    page.on("download", (file) => files.push(file.url()));
    page.on("request", (request) => {
      if (request.url().endsWith("/backups")) preparations++;
    });
    await page.route("**/api/v1/downloads/*/status", (route) => {
      checks++;
      if (checks === 1)
        return route.fulfill({
          status: 403,
          json: { code: "reauthentication_required", message: "Confirm again" },
        });
      if (checks === 2)
        return route.fulfill({
          status: 404,
          json: {
            code: "download_expired",
            message:
              "This download has expired or was already used. Prepare it again.",
          },
        });
      return route.continue();
    });
    await page.getByRole("button", { name: "Back up now" }).click();
    const dialog = page.getByRole("dialog", { name: "Back up Keeps" });
    await dialog
      .getByLabel("Passphrase", { exact: true })
      .fill("e2e backup passphrase");
    await dialog
      .getByLabel("Type the passphrase again")
      .fill("e2e backup passphrase");
    const submit = dialog.getByRole("button", { name: "Download backup" });
    await submit.click();
    const prompt = page.getByRole("dialog", { name: "Confirm it's you" });
    await prompt.getByLabel("Password", { exact: true }).fill(PASSWORD);
    await prompt.getByRole("button", { name: "Confirm", exact: true }).click();
    await expect(dialog.getByText(/Prepare it again/)).toBeVisible();
    expect(files).toEqual([]);
    expect(preparations).toBe(1);
    const next = page.waitForEvent("download");
    await submit.click();
    expect(await (await next).failure()).toBeNull();
    expect(preparations).toBe(2);
    expect(files).toHaveLength(1);
  });

  test("download handoff: expired export can be prepared again", async ({
    page,
  }) => {
    await page.goto("/account/data");
    let preparations = 0;
    page.on("request", (r) => {
      if (r.url().endsWith("/exports")) preparations++;
    });
    await page.route(
      "**/api/v1/downloads/*/status",
      (route) =>
        route.fulfill({
          status: 404,
          json: {
            code: "download_expired",
            message:
              "This download has expired or was already used. Prepare it again.",
          },
        }),
      { times: 1 },
    );
    await page.getByRole("button", { name: "Export", exact: true }).click();
    const submit = page.getByRole("button", { name: "Download", exact: true });
    await submit.click();
    await expect(page.getByText(/Prepare it again/)).toBeVisible();
    const next = page.waitForEvent("download");
    await submit.click();
    expect(await (await next).failure()).toBeNull();
    expect(preparations).toBe(2);
  });

  for (const operation of ["restore", "purge"]) {
    for (const [count, slow] of [
      [49, false],
      [49, true],
      [97, false],
      [97, true],
    ] as const) {
      test(`trash paging: ${operation} among ${count} records${slow ? " during Show more" : ""}`, async ({
        page,
      }) => {
        await page.goto("/items");
        // Use the real API so each distinct label maps to one known server ID.
        const seeded = await page.evaluate(async (count) => {
          const session = await (await fetch("/api/v1/session")).json();
          const headers = {
            "X-CSRF-Token": session.csrfToken,
            "Content-Type": "application/json",
          };
          const rows: { id: number; name: string }[] = [];
          for (let n = 0; n < count; n++) {
            const name = "Paging fixture " + n;
            const created = await fetch("/api/v1/items", {
              method: "POST",
              headers,
              body: JSON.stringify({ name }),
            });
            if (!created.ok) throw new Error("create " + created.status);
            const { id } = await created.json();
            const deleted = await fetch("/api/v1/items/" + id, {
              method: "DELETE",
              headers,
            });
            if (!deleted.ok) throw new Error("trash " + deleted.status);
            rows.push({ id, name });
          }
          return rows;
        }, count);
        await page.goto("/trash");
        const rows = page.getByRole("button", {
          name: /^Restore Paging fixture/,
        });
        const more = page.getByRole("button", { name: "Show more" });
        const labels = () =>
          rows.evaluateAll((nodes) =>
            nodes.map((node) => node.getAttribute("aria-label")),
          );
        const byLabel = new Map(
          seeded.map((row) => ["Restore " + row.name, row.id]),
        );
        const ids = async () =>
          (await labels())
            .map((label) => byLabel.get(label!))
            .sort((a, b) => a! - b!);
        await expect(rows).toHaveCount(PAGE_SIZE);
        const initial = await labels();
        const first = seeded.find(
          (row) => initial[0] === "Restore " + row.name,
        )!;
        const mutate = async (name: string) => {
          if (operation === "restore") {
            await page
              .getByRole("button", { name: "Restore " + name, exact: true })
              .click();
          } else {
            await page
              .getByRole("button", {
                name: "Delete permanently: " + name,
                exact: true,
              })
              .click();
            await page
              .getByRole("dialog")
              .getByRole("button", { name: "Delete permanently" })
              .click();
          }
        };
        const endpoint =
          operation === "restore"
            ? `**/api/v1/items/${first.id}/restore`
            : `**/api/v1/trash/${first.id}`;
        await page.route(
          endpoint,
          (route) =>
            route.fulfill({
              status: 503,
              json: { code: "maintenance", message: "Mutation rejected" },
            }),
          { times: 1 },
        );
        await mutate(first.name);
        await expect(page.getByText("Mutation rejected")).toBeVisible();
        if (operation === "purge")
          await page
            .getByRole("dialog")
            .getByRole("button", { name: "Cancel" })
            .click();
        expect(await labels()).toEqual(initial);
        await expect(more).toBeEnabled();

        let release!: () => void;
        const delayed = new Promise<void>((resolve) => {
          release = resolve;
        });
        let held = false;
        if (slow) {
          await page.route(
            "**/api/v1/items?*cursor=*",
            async (route) => {
              const response = await route.fetch();
              held = true;
              await delayed;
              await route.fulfill({ response });
            },
            { times: 1 },
          );
          await more.click();
          await expect.poll(() => held).toBe(true);
          await expect(more).toBeDisabled();
        }
        try {
          await mutate(first.name);
          await expect(
            page.getByRole("button", {
              name: "Restore " + first.name,
              exact: true,
            }),
          ).toHaveCount(0);
        } finally {
          release();
        }
        await expect(page.locator('ul[aria-busy="true"]')).toHaveCount(0);
        while (await more.isVisible()) {
          const before = await labels();
          await more.click();
          await expect
            .poll(
              async () =>
                !(await more.isVisible()) ||
                (await rows.count()) > before.length,
            )
            .toBe(true);
        }
        const survivors = seeded.filter((row) => row.id !== first.id);
        await expect
          .poll(ids)
          .toEqual(survivors.map((row) => row.id).sort((a, b) => a - b));
        await expect(more).toHaveCount(0);

        if (count === 97) {
          // A committed write followed by a failed window refresh must be
          // retried as a read, preserving both loaded pages.
          await page.route(
            "**/api/v1/items?deleted=1*",
            (route) =>
              route.fulfill({
                status: 503,
                json: { code: "maintenance", message: "Refresh interrupted" },
              }),
            { times: 1 },
          );
          const next = survivors.pop()!;
          await mutate(next.name);
          await expect(page.getByText("Refresh interrupted")).toBeVisible();
          await page.getByRole("button", { name: "Try again" }).click();
          await expect(page.getByText("Refresh interrupted")).toHaveCount(0);
          await expect(page.locator('ul[aria-busy="true"]')).toHaveCount(0);
          await expect
            .poll(ids)
            .toEqual(survivors.map((row) => row.id).sort((a, b) => a - b));
          await expect(more).toHaveCount(0);
        }

        // Clean up only this journey's records in the disposable household.
        await page.evaluate(
          async ({ seeded, survivors, operation }) => {
            const session = await (await fetch("/api/v1/session")).json();
            const remove = async (path: string) => {
              const response = await fetch("/api/v1/" + path, {
                method: "DELETE",
                headers: { "X-CSRF-Token": session.csrfToken },
              });
              if (!response.ok) throw new Error("cleanup " + response.status);
            };
            for (const row of seeded) {
              if (!survivors.some((item) => item.id === row.id)) {
                if (operation === "purge") continue;
                await remove("items/" + row.id);
              }
              await remove("trash/" + row.id);
            }
          },
          { seeded, survivors, operation },
        );
      });
    }
  }

  // Start in the empty household so the first unassigned item changes navigation.
  test("room refresh: moves, Undo, trash and rejected moves keep costs and chips current", async ({
    page,
  }) => {
    const session = await page.request.get("/api/v1/session");
    const headers = {
      Origin: new URL(session.url()).origin,
      "X-CSRF-Token": (await session.json()).csrfToken,
    };
    const post = async (path: string, data: object) => {
      const result = await page.request.post("/api/v1/" + path, {
        headers,
        data,
      });
      await expect(result).toBeOK();
      return result.json();
    };
    const studio = await post("groups/rooms", { name: "Studio" });
    const annex = await post("groups/rooms", { name: "Annex" });
    const lamp = await post("items", {
      name: "Studio lamp",
      room: "Studio",
      pricePaid: { currency: "GBP", amount: "17" },
    });
    const actions = page.getByRole("button", {
      name: "Actions for Studio lamp",
    });
    const chip = (name: string) =>
      page.getByRole("link", { name, exact: true });
    const unassigned = chip("Unassigned");
    const facts = page
      .locator("section")
      .filter({ has: page.getByRole("heading", { name: /^(Studio|Annex)$/ }) })
      .locator("p[aria-live]");
    const move = async (room: string) => {
      await actions.click();
      await page
        .getByRole("menuitem", { name: "Move to another room" })
        .click();
      const dialog = page.getByRole("dialog", { name: "Move Studio lamp" });
      await dialog.getByLabel("Room").selectOption({ label: room });
      await dialog.getByRole("button", { name: "Move", exact: true }).click();
    };
    const undo = () =>
      page.getByRole("button", { name: "Undo", exact: true }).click();
    const full = async () => {
      await expect(facts).toHaveText("1 item · £17 total");
      await expect(actions).toBeVisible();
      await expect(unassigned).toHaveCount(0);
    };
    const empty = async () => {
      await expect(facts).toHaveText("0 items");
      await expect(actions).toHaveCount(0);
    };

    await page.goto("/items?room=" + studio.id);
    await full();
    await move("No room");
    await empty();
    await expect(unassigned).toBeVisible();
    await undo();
    await full();

    const roomChips = page
      .getByRole("navigation", { name: "Rooms" })
      .getByRole("link");
    await expect(roomChips).toHaveText(["All", "Studio", "Annex"]);
    await move("Annex");
    await empty();
    await expect(roomChips).toHaveText(["All", "Annex", "Studio"]);
    await expect(unassigned).toHaveCount(0);
    await chip("Annex").click();
    await full();
    await undo();
    await empty();
    await expect(roomChips).toHaveText(["All", "Studio", "Annex"]);
    await chip("Studio").click();
    await full();

    await actions.click();
    await page.getByRole("menuitem", { name: "Move to trash" }).click();
    await empty();
    await expect(unassigned).toHaveCount(0);
    await undo();
    await full();

    await page.route("**/api/v1/items/" + lamp.id, (route) =>
      route.request().method() === "PUT"
        ? route.fulfill({ status: 503, json: { code: "maintenance" } })
        : route.continue(),
    );
    await move("No room");
    await expect(page.getByText(/Couldn't move the item/)).toBeVisible();
    await full();
    await page.unroute("**/api/v1/items/" + lamp.id);

    // An older cost response must not overwrite Undo.
    let release!: () => void;
    const paused = new Promise<void>((resolve) => {
      release = resolve;
    });
    let held = false;
    await page.route("**/api/v1/items/room-costs", async (route) => {
      const response = await route.fetch();
      if (!held) {
        held = true;
        await paused;
      }
      await route.fulfill({ response });
    });
    await move("No room");
    await expect.poll(() => held).toBe(true);
    await empty();
    await expect(unassigned).toBeVisible();
    await undo();
    await full();
    const late = page.waitForResponse("**/api/v1/items/room-costs");
    release();
    await late;
    await full();

    await page.goto("/");
    await move("No room");
    await expect(unassigned).toBeVisible();
    await unassigned.click();
    await expect(actions).toBeVisible();
    await undo();
    await expect(actions).toHaveCount(0);
    await expect(unassigned).toHaveCount(0);
    await chip("Studio").click();
    await full();
    const costs = await (
      await page.request.get("/api/v1/items/room-costs")
    ).json();
    expect(costs.rooms[studio.id].totals.GBP).toBe("17.00");
    expect(costs.rooms[annex.id]?.totals.GBP).toBeUndefined();

    // Return this disposable household to its initial state for the other journeys.
    await page.goto("/");
    await actions.click();
    await page.getByRole("menuitem", { name: "Move to trash" }).click();
    await expect(
      page.getByRole("heading", { name: "Add your first item" }),
    ).toBeVisible();
    for (const path of [
      `trash/${lamp.id}`,
      `groups/rooms/${studio.id}`,
      `groups/rooms/${annex.id}`,
    ]) {
      await expect(
        await page.request.delete("/api/v1/" + path, { headers }),
      ).toBeOK();
    }
  });

  test("name-only manual capture saves with one click and no taxonomy", async ({
    page,
  }) => {
    await page.goto("/add");
    await capture(page, "04-add-item-dark");
    await expectAccessible(page, "add item");
    await action(page, "Add manually").click();
    await expect(
      page.getByRole("heading", { name: "Add item manually" }),
    ).toBeVisible();
    await capture(page, "07-add-manually-dark");
    await expectAccessible(page, "manual");
    const started = Date.now();
    await page.getByLabel("Name").fill("Cordless drill");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Cordless drill" }),
    ).toBeVisible();
    expect(Date.now() - started).toBeLessThan(30_000);
    await expect(page.getByText("Saved")).toBeVisible();
  });

  test("a refresh keeps the manual form's latest details, uploads and save", async ({
    page,
  }) => {
    const name = "Desk lamp kept over a refresh";
    const room = () => page.getByLabel("Room");
    const showDetails = async () => {
      if (!(await room().isVisible())) {
        await page.getByRole("button", { name: "More details" }).click();
      }
    };
    await page.goto("/add");
    await action(page, "Add manually").click();
    await page.getByLabel("Name").fill(name);
    await showDetails();
    await room().fill("Study");
    await page
      .locator('input[type="file"]')
      .nth(0)
      .setInputFiles(pngFile("lamp.png"));
    await expect(
      page.getByRole("button", { name: "Remove lamp.png" }),
    ).toBeVisible();

    await page.reload();
    await expect(page.getByLabel("Name")).toHaveValue(name);
    await showDetails();
    await expect(room()).toHaveValue("Study");
    await expect(
      page.getByRole("button", { name: "Remove lamp.png" }),
    ).toBeVisible();

    // The first save reaches the server, but its answer is lost.
    let answerLost = false;
    await page.route("**/api/v1/items", async (route) => {
      if (answerLost || route.request().method() !== "POST") {
        await route.fallback();
        return;
      }
      answerLost = true;
      await route.fetch();
      await route.abort("connectionreset");
    });
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(page.getByText(/Couldn't reach Keeps/)).toBeVisible();
    await page.reload();
    await expect(page.getByLabel("Name")).toHaveValue(name);
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(page.getByRole("heading", { name })).toBeVisible();
    const itemId = new URL(page.url()).pathname.split("/").pop();
    const found = await (
      await page.request.get(`/api/v1/items?q=${encodeURIComponent(name)}`)
    ).json();
    expect(found.total).toBe(1);
    const saved = await (
      await page.request.get(`/api/v1/items/${itemId}`)
    ).json();
    expect(saved.photos).toHaveLength(1);

    // A new hand-over starts clean and resumes its own draft.
    await page.goto("/add");
    await action(page, "Add manually").click();
    await page.getByLabel("Name").fill("First entry, left open");
    await page.goto("/add");
    await action(page, "Upload receipt").click();
    await expect(page.getByLabel("Name")).toHaveValue("");
    await page.getByLabel("Name").fill("Second entry");
    await page.reload();
    await expect(page.getByLabel("Name")).toHaveValue("Second entry");
    await page.getByRole("button", { name: "Cancel" }).click();
  });

  test("manual item with photo, invoice, price, date and new room", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Sage Barista Express Coffee Machine");
    await page.getByLabel("Price paid", { exact: false }).first().fill("599");
    await page.getByLabel("Purchase date").fill("2024-03-12");
    const fileInputs = page.locator('input[type="file"]');
    await fileInputs.nth(0).setInputFiles(pngFile("coffee.png"));
    await fileInputs.nth(1).setInputFiles({
      name: "invoice.pdf",
      mimeType: "application/pdf",
      buffer: Buffer.from("%PDF-1.4\n%%EOF"),
    });
    await expect(page.getByText("coffee.png")).toBeVisible();
    await page.getByRole("button", { name: "More details" }).click();
    await page.getByLabel("Room").fill("Kitchen");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", {
        name: "Sage Barista Express Coffee Machine",
      }),
    ).toBeVisible();
    await expect(page.getByText("£599")).toBeVisible();
    await capture(page, "08-item-detail-dark");
    await expectAccessible(page, "item detail");

    await action(page, "Documents").click();
    await expect(page.getByText("invoice.pdf")).toBeVisible();
    await capture(page, "10-documents-dark");
    await expectAccessible(page, "item documents");
    const downloadPromise = page.waitForEvent("download");
    await action(page, /Download/).click();
    const download = await downloadPromise;
    expect(download.suggestedFilename()).toBe("invoice.pdf");
  });

  test("find evidence later: search, open, invoice", async ({ page }) => {
    await page.goto("/items");
    await page
      .getByRole("searchbox")
      .or(page.getByLabel("Search items"))
      .first()
      .fill("coffee");
    await expect(
      page.getByText("Sage Barista Express Coffee Machine"),
    ).toBeVisible();
    await expect(page.getByText("Cordless drill")).toHaveCount(0);
    await page.goto("/items");
    await expect(action(page, /Kitchen/)).toBeVisible();
    await capture(page, "03-items-dark");
    await expectAccessible(page, "items");
  });

  test("failed and refused links keep the URL and offer manual entry", async ({
    page,
  }) => {
    await page.goto("/add");
    await page
      .getByLabel("Product link")
      .fill(
        "https://bucket.example.com/invoice.pdf?X-Amz-Signature=abc&X-Amz-Credential=x",
      );
    await action(page, /Get details/).click();
    await expect(page.getByText(/private invoice link/i)).toBeVisible();
    await page.getByLabel("Product link").fill("https://192.168.10.20/router");
    await action(page, /Get details/).click();
    await expect(page.getByText(/public shop pages/i)).toBeVisible();
    await action(page, "Add manually").click();
    await expect(page.getByText(/192\.168\.10\.20/).first()).toBeVisible();
  });

  test("organise: room with description and photo, three views, choice remembered", async ({
    page,
  }) => {
    await page.goto("/organise/rooms");
    await expect(page.getByText("Kitchen")).toBeVisible();
    await capture(page, "09-organise-dark");
    await expectAccessible(page, "organise");
    await page.getByRole("button", { name: /Create room/ }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("Name").fill("Garage");
    await dialog
      .getByLabel(/Description/)
      .fill("Tools and the bike, left of the door");
    await dialog
      .locator('input[type="file"]')
      .setInputFiles(pngFile("garage.png"));
    await expect(
      dialog.getByRole("button", { name: "Remove photo" }),
    ).toBeVisible();
    await dialog.getByRole("button", { name: "Save" }).click();
    await expect(
      page.getByText("Tools and the bike, left of the door"),
    ).toBeVisible();
    await expect(page.getByLabel("Cost of items in rooms")).toContainText(
      "All rooms £599",
    );
    await expect(page.getByText(/1 item · £599/)).toBeVisible();

    await page.getByRole("button", { name: "Cards" }).click();
    await expect(page.locator('[data-view="cards"]')).toBeVisible();
    await expect(page.getByRole("button", { name: "Cards" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await capture(page, "09-organise-cards-dark");
    await expectAccessible(page, "organise cards");
    await page.reload();
    await expect(page.locator('[data-view="cards"]')).toBeVisible();

    await page.getByRole("button", { name: "List" }).click();
    await expect(page.locator('[data-view="list"]')).toBeVisible();
    await capture(page, "09-organise-list-dark");
    await page.getByRole("button", { name: "Wide" }).click();
    await expect(page.locator('[data-view="wide"]')).toBeVisible();

    await page
      .getByRole("button", { name: /More actions for Garage|Garage/ })
      .last()
      .click();
    await page.getByRole("menuitem", { name: "Edit" }).click();
    const edit = page.getByRole("dialog");
    await expect(edit.getByLabel(/Description/)).toHaveValue(
      "Tools and the bike, left of the door",
    );
    await edit.getByRole("button", { name: "Remove photo" }).click();
    await edit.getByRole("button", { name: "Save" }).click();
    await expect(page.getByRole("dialog")).toBeHidden();
  });

  test("cancel leaves Add item and the manual form without saving", async ({
    page,
  }) => {
    await page.goto("/items");
    await action(page, /Add item/).click();
    await expect(page.getByRole("heading", { name: "Add item" })).toBeVisible();
    await page.getByRole("button", { name: "Cancel" }).click();
    await expect(page).toHaveURL(/\/items$/);

    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Should not be saved");
    await page.getByRole("button", { name: "Cancel" }).click();
    await page.goto("/items?q=should");
    await expect(page.getByText("Should not be saved")).toHaveCount(0);
  });

  test("the Account tab holds only account and household settings", async ({
    page,
  }) => {
    await page.goto("/account/account");
    await expect(
      page.getByRole("heading", { name: "Your account" }),
    ).toBeVisible();
    await expect(
      page.getByRole("heading", { name: "Household" }),
    ).toBeVisible();
    await expect(page.getByRole("radio", { name: /Dark/ })).toHaveCount(0);
    await expect(page.getByText(/Passkeys/)).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Sign out" })).toHaveCount(1);
  });

  test("condition and warranty: set, see, edit and filter", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Dishwasher with warranty");
    await page.getByLabel(/Condition/).selectOption({ label: "Good" });
    await page.getByLabel(/Warranty until/).fill("2099-06-30");
    await capture(page, "07-condition-warranty-dark");
    await expectAccessible(page, "manual with condition");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Dishwasher with warranty" }),
    ).toBeVisible();
    await expect(page.getByText("Good", { exact: true })).toBeVisible();
    await expect(page.getByText(/In warranty until/)).toBeVisible();

    await page.getByRole("button", { name: "Edit" }).first().click();
    await page.getByLabel(/Condition/).selectOption({ label: "Fair" });
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(page.getByText("Fair", { exact: true })).toBeVisible();

    await page.goto("/items?condition=fair");
    await expect(page.getByText("Dishwasher with warranty")).toBeVisible();
    await expect(page.getByText("Cordless drill")).toHaveCount(0);
    await page.goto("/items?inWarranty=1");
    await expect(page.getByText("Dishwasher with warranty")).toBeVisible();
    await expect(page.getByText("Cordless drill")).toHaveCount(0);
  });

  test("a connection problem on load offers Retry instead of loading forever or signing out", async ({
    page,
  }) => {
    for (const failing of ["**/api/v1/bootstrap", "**/api/v1/session"]) {
      let failOnce = true;
      await page.route(failing, async (route) => {
        if (route.request().method() === "GET" && failOnce) {
          failOnce = false;
          await route.fulfill({
            status: 503,
            contentType: "application/json",
            body: "{}",
          });
          return;
        }
        await route.continue();
      });
      await page.goto("/items");
      await expect(
        page.getByRole("heading", { name: "Can't reach Keeps" }),
      ).toBeVisible();
      await expect(page).toHaveURL(/\/items$/);
      await page.getByRole("button", { name: "Try again" }).click();
      await expect(
        page.getByRole("heading", { name: "Your items" }),
      ).toBeVisible();
      await page.unroute(failing);
    }
  });

  test("measurements are saved with their units and shown only when given", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Wardrobe with measurements");
    await page.getByRole("button", { name: "More details" }).click();
    await page.getByLabel("Width").fill("80");
    await page.getByLabel("Height").fill("201.5");
    await page.getByLabel("Size unit").selectOption("cm");
    await page.getByLabel("Weight", { exact: true }).fill("64");
    await page.getByLabel(/Fitting note/).fill("x".repeat(1001));
    await expect(
      page.getByText(/The fitting note has 1001 characters; keep it to 1000/),
    ).toBeVisible();
    await page.getByLabel(/Fitting note/).fill("Needs an 85 cm doorway");
    await capture(page, "07-measurements-dark");
    await expectAccessible(page, "measurements");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Wardrobe with measurements" }),
    ).toBeVisible();
    await expect(page.getByText("80 × 201.5 cm (W × H)")).toBeVisible();
    await expect(page.getByText("64 kg")).toBeVisible();
    await expect(page.getByText("Needs an 85 cm doorway")).toBeVisible();
  });

  test("parts and consumables are recorded, edited and removed on the item", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Vacuum with bags");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Vacuum with bags" }),
    ).toBeVisible();
    await page.getByRole("button", { name: "Parts and consumables" }).click();
    await page.getByRole("button", { name: "Add a part" }).click();
    await page.getByLabel("Part", { exact: true }).fill("Vacuum bags");
    await page.getByLabel(/Part number/).fill("VB-12");
    await page.getByLabel(/Where to find it/).fill("not a link");
    await page.getByRole("button", { name: "Save part" }).click();
    await expect(
      page.getByText("Enter a full web address starting with https://"),
    ).toBeVisible();
    await page
      .getByLabel(/Where to find it/)
      .fill("https://maker.example/bags");
    await page.getByRole("button", { name: "Save part" }).click();
    await expect(
      page.getByRole("button", { name: "Parts and consumables (1)" }),
    ).toBeVisible();
    await expect(page.getByText("VB-12")).toBeVisible();
    await expect(page.getByRole("link", { name: "Source" })).toHaveAttribute(
      "href",
      "https://maker.example/bags",
    );
    await capture(page, "08-parts-dark");
    await expectAccessible(page, "parts");
    await page.getByRole("button", { name: "Edit Vacuum bags" }).click();
    await page.getByLabel(/Part number/).fill("VB-14");
    await page.getByRole("button", { name: "Save part" }).click();
    await expect(page.getByText("VB-14")).toBeVisible();
    await page.getByRole("button", { name: "Remove Vacuum bags" }).click();
    await expect(page.getByText("VB-14")).toHaveCount(0);
  });

  test("matching units keep their own serials, and the quantity can't fall below them", async ({
    page,
  }) => {
    const unitsPanel = page.getByRole("button", { name: /Individual units/ });
    await page.goto("/add/manual");
    await page.getByLabel(/^Name/).fill("Pair of bookshelf speakers");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Pair of bookshelf speakers" }),
    ).toBeVisible();
    const itemId = new URL(page.url()).pathname.split("/").pop();
    await expect(unitsPanel).toHaveCount(0);

    await page.getByRole("button", { name: "Edit" }).first().click();
    await page.getByLabel(/^Quantity/).fill("2");
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(
      page.getByRole("button", { name: "Save changes" }),
    ).toBeHidden();

    await page.getByRole("button", { name: "Individual units" }).click();
    await page.getByRole("button", { name: "Identify a unit" }).click();
    await page.getByRole("button", { name: "Save unit" }).click();
    await expect(
      page.getByText(
        "Enter a label, like Left speaker, or the unit's serial number.",
      ),
    ).toBeVisible();
    await page.getByLabel(/^Label/).fill("Left speaker");
    await page.getByLabel(/^Serial number/).fill("SN-L1");
    await page.getByRole("button", { name: "Save unit" }).click();
    await expect(
      page.getByRole("button", { name: "Individual units (1 of 2)" }),
    ).toBeVisible();
    await page.getByRole("button", { name: "Identify a unit" }).click();
    await page.getByLabel(/^Serial number/).fill("SN-R2");
    await page.getByRole("button", { name: "Save unit" }).click();
    await expect(
      page.getByRole("button", { name: "Individual units (2 of 2)" }),
    ).toBeVisible();
    await expect(page.getByText("Unit 2", { exact: true })).toBeVisible();
    await expect(page.getByText("SN-R2")).toBeVisible();
    await expect(
      page.getByText(
        "Every unit is identified. Raise the quantity to identify another.",
      ),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: "Identify a unit" }),
    ).toHaveCount(0);
    await page.getByRole("button", { name: "Edit Left speaker" }).click();
    await page.getByLabel(/^Serial number/).fill("SN-L1B");
    await page.getByRole("button", { name: "Save unit" }).click();
    await expect(page.getByText("SN-L1B")).toBeVisible();
    await capture(page, "08-units-dark");
    await expectAccessible(page, "units");

    // Lowering the quantity asks which unit is gone instead of guessing.
    await page.getByRole("button", { name: "Edit" }).first().click();
    await page.getByLabel(/^Quantity/).fill("1");
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(
      page.getByText(/2 units are identified under Individual units/),
    ).toBeVisible();
    await page.getByRole("button", { name: "Remove Unit 2" }).click();
    await expect(
      page.getByRole("button", { name: "Individual units (1 of 2)" }),
    ).toBeVisible();
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(
      page.getByRole("button", { name: "Save changes" }),
    ).toBeHidden();

    const saved = await (
      await page.request.get(`/api/v1/items/${itemId}`)
    ).json();
    expect(saved.quantity).toBe(1);
    expect(saved.units).toEqual([
      expect.objectContaining({
        label: "Left speaker",
        serialNumber: "SN-L1B",
      }),
    ]);
    await expect(page.getByText("SN-L1B")).toBeVisible();
  });

  test("adding from a room's page starts the item in that room, by hand or from a link", async ({
    page,
  }) => {
    const roomField = page.getByLabel(/^Room/);
    const expectBikeShed = async () => {
      await expect(roomField).toBeVisible();
      await expect(roomField).toHaveValue("Bike shed");
    };
    await page.goto("/items");
    const roomId = await page.evaluate(async () => {
      const session = await (await fetch("/api/v1/session")).json();
      const response = await fetch("/api/v1/groups/rooms", {
        method: "POST",
        headers: {
          "X-CSRF-Token": session.csrfToken,
          "Content-Type": "application/json",
        },
        body: JSON.stringify({ name: "Bike shed" }),
      });
      if (!response.ok) throw new Error(`room ${response.status}`);
      return (await response.json()).id as number;
    });

    // From all items, nothing picks a room.
    await page.getByRole("link", { name: "Add item" }).first().click();
    await page.getByRole("button", { name: "Add manually" }).click();
    await expect(roomField).toBeHidden();
    await page.getByRole("button", { name: "Cancel" }).click();

    await page.goto(`/items?room=${roomId}`);
    await expect(
      page.getByRole("heading", { name: "Bike shed" }),
    ).toBeVisible();
    await page.getByRole("link", { name: "Add item" }).first().click();
    await page.getByRole("button", { name: "Add manually" }).click();
    await expectBikeShed();
    await page.getByLabel(/^Name/).fill("Tyre inflator");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Tyre inflator" }),
    ).toBeVisible();
    const itemId = new URL(page.url()).pathname.split("/").pop();
    const saved = await (
      await page.request.get(`/api/v1/items/${itemId}`)
    ).json();
    expect(saved.room?.name).toBe("Bike shed");

    // A shop link started from the room keeps it, through the review and
    // into Add manually instead.
    const draft = {
      id: "bike-shed-link",
      state: "done",
      sourceUrl: "https://shop.example/inflator",
      sourceHost: "shop.example",
      candidates: [
        {
          name: "Cordless inflator",
          description: "",
          brand: "",
          model: "",
          sku: "",
          listingPrice: null,
          availability: "",
          seller: "",
          imageIds: [],
        },
      ],
      pageTitle: "Cordless inflator",
      partial: false,
    };
    await page.route("**/api/v1/imports**", (route) =>
      route.fulfill({ json: draft }),
    );
    await page.goto(`/items?room=${roomId}`);
    await page.getByRole("link", { name: "Add item" }).first().click();
    await page.getByLabel(/^Product link/).fill(draft.sourceUrl);
    await page.getByRole("button", { name: "Get details" }).click();
    await expect(
      page.getByRole("heading", { name: "Review item" }),
    ).toBeVisible();
    await expectBikeShed();
    await page.getByRole("button", { name: "Add manually instead" }).click();
    await expect(page.getByLabel(/^Name/)).toHaveValue("Cordless inflator");
    await expectBikeShed();

    // Still fetching: Add manually instead on the progress screen keeps it.
    await page.unroute("**/api/v1/imports**");
    await page.route("**/api/v1/imports**", (route) =>
      route.fulfill({ json: { ...draft, state: "running", candidates: [] } }),
    );
    await page.goto(`/items?room=${roomId}`);
    await page.getByRole("link", { name: "Add item" }).first().click();
    await page.getByLabel(/^Product link/).fill(draft.sourceUrl);
    await page.getByRole("button", { name: "Get details" }).click();
    await page.getByRole("button", { name: "Add manually instead" }).click();
    await expect(page.getByLabel(/^Name/)).toHaveValue("");
    await expectBikeShed();
    await page.unroute("**/api/v1/imports**");
  });

  test("an item moves to another room from its menu, and Undo moves it back", async ({
    page,
  }) => {
    await page.goto("/items");
    const seeded = await page.evaluate(async () => {
      const session = await (await fetch("/api/v1/session")).json();
      const post = async (path: string, body: object) => {
        const response = await fetch(path, {
          method: "POST",
          headers: {
            "X-CSRF-Token": session.csrfToken,
            "Content-Type": "application/json",
          },
          body: JSON.stringify(body),
        });
        if (!response.ok) throw new Error(`${path} ${response.status}`);
        return response.json();
      };
      const porch = await post("/api/v1/groups/rooms", { name: "Porch" });
      await post("/api/v1/groups/rooms", { name: "Loft" });
      const ladder = await post("/api/v1/items", {
        name: "Folding ladder",
        room: "Porch",
        notes: "Six steps",
      });
      return { porch: porch.id as number, ladder: ladder.id as number };
    });
    const ladder = async () =>
      (await page.request.get(`/api/v1/items/${seeded.ladder}`)).json();
    const openMove = async () => {
      await page
        .getByRole("button", { name: "Actions for Folding ladder" })
        .click();
      await page
        .getByRole("menuitem", { name: "Move to another room" })
        .click();
      return page.getByRole("dialog", { name: "Move Folding ladder" });
    };

    await page.goto(`/items?room=${seeded.porch}`);
    let dialog = await openMove();
    await expect(dialog.getByLabel("Room")).toHaveValue("Porch");
    await expect(dialog.getByRole("button", { name: "Move" })).toBeDisabled();
    await dialog.getByLabel("Room").selectOption("Loft");
    await capture(page, "03-move-to-room-dark");
    await expectAccessible(page, "move to room");
    await dialog.getByRole("button", { name: "Move" }).click();
    await expect(page.getByText("Moved to Loft")).toBeVisible();
    await expect(
      page.getByRole("link", { name: "Folding ladder" }),
    ).toHaveCount(0);
    let saved = await ladder();
    expect(saved.room?.name).toBe("Loft");
    expect(saved.notes).toBe("Six steps");

    await page.getByRole("button", { name: "Undo" }).click();
    await expect(
      page.getByRole("link", { name: "Folding ladder" }),
    ).toBeVisible();
    saved = await ladder();
    expect(saved.room?.name).toBe("Porch");

    // From Home, out of every room.
    await page.goto("/");
    dialog = await openMove();
    await dialog.getByLabel("Room").selectOption({ label: "No room" });
    await dialog.getByRole("button", { name: "Move" }).click();
    await expect(page.getByText("No longer in a room")).toBeVisible();
    saved = await ladder();
    expect(saved.room).toBeNull();
    expect(saved.notes).toBe("Six steps");
  });

  test("Undo doesn't take back a later move made in another tab", async ({
    page,
    context,
  }) => {
    await page.goto("/items");
    const seeded = await page.evaluate(async () => {
      const session = await (await fetch("/api/v1/session")).json();
      const post = async (path: string, body: object) => {
        const response = await fetch(path, {
          method: "POST",
          headers: {
            "X-CSRF-Token": session.csrfToken,
            "Content-Type": "application/json",
          },
          body: JSON.stringify(body),
        });
        if (!response.ok) throw new Error(`${path} ${response.status}`);
        return response.json();
      };
      const hallway = await post("/api/v1/groups/rooms", { name: "Hallway" });
      await post("/api/v1/groups/rooms", { name: "Cellar" });
      await post("/api/v1/groups/rooms", { name: "Balcony" });
      const stool = await post("/api/v1/items", {
        name: "Step stool",
        room: "Hallway",
      });
      return { hallway: hallway.id as number, stool: stool.id as number };
    });

    await page.goto(`/items?room=${seeded.hallway}`);
    await page.getByRole("button", { name: "Actions for Step stool" }).click();
    await page.getByRole("menuitem", { name: "Move to another room" }).click();
    const dialog = page.getByRole("dialog", { name: "Move Step stool" });
    await dialog.getByLabel("Room").selectOption("Cellar");
    await dialog.getByRole("button", { name: "Move" }).click();
    await expect(page.getByText("Moved to Cellar")).toBeVisible();

    // Another tab moves it on before Undo is pressed here.
    const other = await context.newPage();
    await other.goto("/items");
    await other.evaluate(async (itemId) => {
      const session = await (await fetch("/api/v1/session")).json();
      const item = await (await fetch(`/api/v1/items/${itemId}`)).json();
      const response = await fetch(`/api/v1/items/${itemId}`, {
        method: "PUT",
        headers: {
          "X-CSRF-Token": session.csrfToken,
          "Content-Type": "application/json",
          "If-Match": `"${item.revision}"`,
        },
        body: JSON.stringify({ name: item.name, room: "Balcony" }),
      });
      if (!response.ok) throw new Error(`move ${response.status}`);
    }, seeded.stool);
    await other.close();

    await page.getByRole("button", { name: "Undo" }).click();
    await expect(page.getByText(/^Not undone/)).toBeVisible();
    const saved = await (
      await page.request.get(`/api/v1/items/${seeded.stool}`)
    ).json();
    expect(saved.room?.name).toBe("Balcony");
  });

  for (const flow of ["manual", "review", "edit", "preset"]) {
    test(`group validation: ${flow} preserves edits and identifies the picker`, async ({
      page,
    }) => {
      const title = "Validation lamp " + flow;
      const button = (name: string) =>
        page.getByRole("button", { name, exact: true });
      if (flow === "review") {
        const fragment = Buffer.from(
          JSON.stringify({
            url: "https://shop.example/validation",
            title,
            metaTags: [],
            structuredData: [
              JSON.stringify({ "@type": "Product", name: title }),
            ],
          }),
        ).toString("base64url");
        await page.goto("/add/from-page#" + fragment);
        await expect(
          page.getByRole("heading", { name: "Review item" }),
        ).toBeVisible();
      } else {
        await page.goto("/add/manual");
        await page.getByLabel("Name").fill(title);
      }
      if (flow === "edit") {
        await button("Save item").click();
        await button("Edit").click();
      } else await button("More details").click();
      const notes = page.getByLabel(/^Notes/);
      await notes.fill("Retain this note");
      const room = page.getByLabel(/^Room/);
      const category = page.getByLabel(/^Category/);
      const tags = page.getByLabel(/^Tags/);
      const collections = page.getByLabel(/^Collections/);
      const valid = "é".repeat(80);
      await room.fill(valid + "a");
      await category.fill(valid + "b");
      await tags.fill(valid + "c");
      await tags.press("Enter");
      await collections.fill(valid + "d");
      await collections.press("Enter");
      const submit = button(flow === "edit" ? "Save changes" : "Save item");
      const presetName = page.getByLabel("Save these details as a preset");
      if (flow === "preset") {
        await button("Use a preset").click();
        await presetName.fill("Boundary preset");
        await button("Save preset").click();
      } else {
        await button("Fewer details").click();
        await submit.click();
      }
      for (const control of [room, category, tags, collections]) {
        await expect(control).toBeVisible();
        await expect(control).toHaveAttribute("aria-invalid", "true");
        await expect(control).toHaveAccessibleDescription(/80/);
      }
      const name = page.getByRole("textbox", { name: /^Name/ }).first();
      await expect(name).not.toHaveAttribute("aria-invalid", "true");
      await expect(name).toHaveValue(title);
      await expect(notes).toHaveValue("Retain this note");
      await room.fill(valid);
      await category.fill(valid);
      for (const control of [tags, collections]) {
        await control.press("Backspace");
        await control.fill(valid);
        await control.press("Enter");
      }
      for (let i = 1; i <= 50; i++) {
        await collections.fill("Collection " + i);
        await collections.press("Enter");
      }
      if (flow === "preset") {
        await button("Use a preset").click();
        await expect(presetName).toHaveValue("Boundary preset");
        await button("Save preset").click();
      } else {
        await button("Fewer details").click();
        await submit.click();
      }
      await expect(collections).toHaveAccessibleDescription(/50/);
      await expect(tags).not.toHaveAttribute("aria-invalid", "true");
      await collections.press("Backspace");
      if (flow === "preset") {
        await button("Use a preset").click();
        await expect(presetName).toHaveValue("Boundary preset");
        await button("Save preset").click();
        await expect(
          page.getByRole("radio", { name: "Boundary preset" }),
        ).toBeVisible();
        await button("Cancel").last().click();
      }
      await submit.click();
      await expect(submit).toBeHidden();
      await expect(page).toHaveURL(/\/items\/\d+$/);
      await expect(
        page.getByText("Retain this note", { exact: true }).first(),
      ).toBeVisible();
      await page.reload();
      await expect(
        page.getByRole("heading", { name: title, exact: true }),
      ).toBeVisible();
      await expect(
        page.getByText("Retain this note", { exact: true }).first(),
      ).toBeVisible();
    });
  }

  test("group validation: applying a full preset to an existing tag", async ({
    page,
  }) => {
    const session = await page.request.get("/api/v1/session");
    const preset = await page.request.post("/api/v1/presets", {
      headers: {
        Origin: new URL(session.url()).origin,
        "X-CSRF-Token": (await session.json()).csrfToken,
      },
      data: {
        name: "Fifty tags",
        tags: Array.from({ length: 50 }, (_, i) => "Label " + i),
        room: "R".repeat(80),
      },
    });
    await expect(preset).toBeOK();
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Preset merge");
    const click = (name: string) =>
      page.getByRole("button", { name, exact: true }).click();
    await click("More details");
    const tags = page.getByLabel(/^Tags/);
    await tags.fill("Existing");
    await tags.press("Enter");
    await click("Use a preset");
    await page.getByRole("radio", { name: "Fifty tags" }).check();
    await click("Fill in");
    await click("Fewer details");
    await click("Save item");
    await expect(tags).toHaveAccessibleDescription(/50/);
    await expect(page.getByLabel(/^Room/)).toHaveValue("R".repeat(80));
    await click("Remove Label 49");
    await click("Save item");
    await expect(page).toHaveURL(/\/items\/\d+$/);
    await page.reload();
    await expect(
      page.getByText("Existing", { exact: true }).first(),
    ).toBeVisible();
  });

  test("a preset fills only empty details and keeps what was typed", async ({
    page,
    context,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Spanner set");
    await page.getByRole("button", { name: "More details" }).click();
    await page.getByLabel(/^Room/).fill("Garage");
    await page.getByLabel(/^Category/).fill("Tools");
    await page.getByRole("button", { name: "Use a preset" }).click();
    const dialog = page.getByRole("dialog", { name: "Presets" });
    await dialog
      .getByLabel("Save these details as a preset")
      .fill("Garage tools");
    await dialog.getByRole("button", { name: "Save preset" }).click();
    await expect(
      dialog.getByRole("radio", { name: "Garage tools" }),
    ).toBeVisible();
    await dialog.getByRole("button", { name: "Cancel" }).click();

    const fresh = await context.newPage();
    await fresh.goto("/add/manual");
    await fresh.getByLabel("Name").fill("Hammer");
    await fresh.getByRole("button", { name: "More details" }).click();
    await fresh.getByLabel(/^Category/).fill("Hand tools");
    await fresh.getByRole("button", { name: "Use a preset" }).click();
    const presets = fresh.getByRole("dialog", { name: "Presets" });
    await presets.getByRole("radio", { name: "Garage tools" }).check();
    await expect(presets.getByText("Room: Garage")).toBeVisible();
    await expect(
      presets.getByText("Keeps what you typed in: Category."),
    ).toBeVisible();
    await capture(fresh, "07-presets-dark");
    await expectAccessible(fresh, "presets");
    await presets.getByRole("button", { name: "Fill in" }).click();
    await expect(fresh.getByLabel(/^Room/)).toHaveValue("Garage");
    await expect(fresh.getByLabel(/^Category/)).toHaveValue("Hand tools");
    await fresh.getByRole("button", { name: "Save item" }).click();
    await expect(fresh.getByRole("heading", { name: "Hammer" })).toBeVisible();
    await expect(fresh.getByText("Hand tools")).toBeVisible();
    await fresh.close();
  });

  test("a conflict keeps my condition and warranty available through Use mine", async ({
    page,
    context,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Fridge edited in two tabs");
    await page.getByLabel(/Condition/).selectOption({ label: "Good" });
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Fridge edited in two tabs" }),
    ).toBeVisible();
    const itemUrl = page.url();

    const other = await context.newPage();
    await other.goto(itemUrl);
    await page.getByRole("button", { name: "Edit" }).first().click();
    await other.getByRole("button", { name: "Edit" }).first().click();
    await other.getByLabel(/Condition/).selectOption({ label: "Fair" });
    await other.getByRole("button", { name: "Save changes" }).click();
    await expect(other.getByText("Fair", { exact: true })).toBeVisible();

    await page.getByLabel(/Condition/).selectOption({ label: "Poor" });
    await page.getByLabel(/Warranty until/).fill("2099-01-31");
    await page.getByRole("button", { name: "Save changes" }).click();
    await page.getByRole("button", { name: "Reload" }).click();
    await expect(page.getByLabel(/Condition/)).toHaveValue("fair");
    const useMine = page.getByRole("button", { name: "Use mine" });
    await expect(useMine).toHaveCount(2);
    await useMine.first().click();
    await useMine.first().click();
    await expect(page.getByLabel(/Condition/)).toHaveValue("poor");
    await expect(page.getByLabel(/Warranty until/)).toHaveValue("2099-01-31");
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(page.getByText("Poor", { exact: true })).toBeVisible();
    await expect(page.getByText(/In warranty until/)).toBeVisible();
    await other.close();
  });

  for (const [kind, field] of [
    ["rooms", "room"],
    ["categories", "category"],
    ["tags", "tags"],
    ["collections", "collections"],
  ] as const) {
    for (const change of ["rename", "delete"]) {
      test(`group conflict: ${kind} ${change}`, async ({ page, context }) => {
        const original = `Original ${kind} ${change}`;
        const renamed = `Renamed ${kind}`;
        const many = field === "tags" || field === "collections";
        const membership = many ? [original] : original;
        const session = await page.request.get("/api/v1/session");
        const created = await page.request.post("/api/v1/items", {
          headers: {
            Origin: new URL(session.url()).origin,
            "X-CSRF-Token": (await session.json()).csrfToken,
          },
          data: { name: `Lamp for ${kind} ${change}`, [field]: membership },
        });
        await expect(created).toBeOK();
        const item = await created.json();
        const path = `/api/v1/items/${item.id}`;
        const notes = "Keep this note";
        await page.goto(`/items/${item.id}`);
        await page.getByRole("button", { name: "Edit", exact: true }).click();
        await page.getByLabel(/^Notes/).fill(notes);

        const other = await context.newPage();
        await other.goto(`/organise/${kind}`);
        await other
          .getByRole("button", { name: `More actions for ${original}` })
          .click();
        const dialog = other.getByRole("dialog");
        if (change === "rename") {
          const name = kind === "rooms" ? "Edit" : "Rename";
          await other.getByRole("menuitem", { name }).click();
          await dialog.getByLabel("Name").fill(renamed);
          await dialog.getByRole("button", { name: "Save" }).click();
        } else {
          await other.getByRole("menuitem", { name: "Delete" }).click();
          await dialog.getByRole("button", { name: "Delete" }).click();
        }
        await expect(dialog).toBeHidden();
        await other.close();

        const save = page.getByRole("button", { name: "Save changes" });
        const stale = page.waitForResponse(
          (r) => r.request().method() === "PUT" && r.url().endsWith(path),
        );
        await save.click();
        const response = await stale;
        expect(response.request().postDataJSON()[field]).toEqual(membership);
        expect(response.status()).toBe(409);
        expect((await response.json()).code).toBe("edit_conflict");
        await expect(
          page.getByText(/was changed somewhere else/),
        ).toBeVisible();

        // Keep only the note. Taking the old group name would recreate it.
        await page.getByRole("button", { name: "Reload" }).click();
        await expect(page.getByLabel(/^Notes/)).toHaveValue("");
        await page
          .getByRole("row")
          .filter({ hasText: notes })
          .getByRole("button", { name: "Use mine" })
          .click();
        await expect(page.getByLabel(/^Notes/)).toHaveValue(notes);
        await save.click();
        await expect(save).toBeHidden();
        await expect(page.getByText(notes, { exact: true })).toBeVisible();
        const saved = await (await page.request.get(path)).json();
        expect(saved.notes).toBe(notes);
        if (change === "rename") {
          const current = { name: renamed };
          expect(saved[field]).toMatchObject(many ? [current] : current);
        } else {
          expect(saved[field]).toEqual(many ? [] : null);
        }
        const groups = await page.request.get(`/api/v1/groups/${kind}`);
        await expect(groups).toBeOK();
        expect(await groups.json()).not.toContainEqual(
          expect.objectContaining({ name: original }),
        );
      });
    }
  }

  test("an open edit doesn't overwrite another tab's save after adding a part", async ({
    page,
    context,
  }) => {
    const conflictTitle = page.getByText(/was changed somewhere else/);
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Lamp edited around a part");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Lamp edited around a part" }),
    ).toBeVisible();
    const itemUrl = page.url();
    const itemId = new URL(itemUrl).pathname.split("/").pop();

    await page.getByRole("button", { name: "Edit" }).first().click();
    await page.getByLabel(/^Notes/).fill("Bulb is E14");

    const other = await context.newPage();
    await other.goto(itemUrl);
    await other.getByRole("button", { name: "Edit" }).first().click();
    await other.getByLabel(/^Name/).fill("Lamp renamed elsewhere");
    await other.getByRole("button", { name: "Save changes" }).click();
    await expect(
      other.getByRole("heading", { name: "Lamp renamed elsewhere" }),
    ).toBeVisible();

    // A part saved while the form is open refreshes the item behind it.
    await page.getByRole("button", { name: "Parts and consumables" }).click();
    await page.getByRole("button", { name: "Add a part" }).click();
    await page.getByLabel("Part", { exact: true }).fill("E14 bulb");
    await page.getByRole("button", { name: "Save part" }).click();
    await expect(
      page.getByRole("button", { name: "Parts and consumables (1)" }),
    ).toBeVisible();

    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(conflictTitle).toBeVisible();
    await page.getByRole("button", { name: "Reload" }).click();
    await expect(page.getByLabel(/^Name/)).toHaveValue(
      "Lamp renamed elsewhere",
    );
    await page.getByLabel(/^Notes/).fill("Bulb is E14");

    // Another save lands after the comparison: that one is caught too.
    await other.getByRole("button", { name: "Edit" }).first().click();
    await other.getByLabel(/Condition/).selectOption({ label: "Fair" });
    await other.getByRole("button", { name: "Save changes" }).click();
    await expect(other.getByText("Fair", { exact: true })).toBeVisible();
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(conflictTitle).toBeVisible();
    await page.getByRole("button", { name: "Reload" }).click();
    await expect(page.getByLabel(/Condition/)).toHaveValue("fair");
    await page.getByLabel(/^Notes/).fill("Bulb is E14");
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(
      page.getByRole("button", { name: "Save changes" }),
    ).toBeHidden();

    const saved = await (
      await page.request.get(`/api/v1/items/${itemId}`)
    ).json();
    expect(saved.name).toBe("Lamp renamed elsewhere");
    expect(saved.notes).toBe("Bulb is E14");
    expect(saved.condition).toBe("fair");
    expect(saved.parts).toHaveLength(1);
    await other.close();
  });

  test("back arrows return to the page you came from", async ({ page }) => {
    await page.goto("/account/data");
    await page
      .getByRole("link", { name: /View/ })
      .or(page.getByRole("button", { name: /View/ }))
      .first()
      .click();
    await expect(
      page.getByRole("heading", { name: "Recently deleted" }),
    ).toBeVisible();
    await page.getByRole("link", { name: "Back" }).click();
    await expect(page).toHaveURL(/\/account\/data$/);

    await page.goto("/trash");
    await page.getByRole("link", { name: "Back" }).click();
    await expect(page).toHaveURL(/\/items$/);
  });

  test("appearance switches to light instantly and persists", async ({
    page,
  }) => {
    await page.goto("/account/appearance");
    await page.getByRole("radio", { name: /Light/ }).check();
    await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
    await page.reload();
    await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
    for (const [route, name] of [
      ["/", "03-home-light"],
      ["/items", "03-items-light"],
      ["/add/manual", "07-add-manually-light"],
      ["/organise/rooms", "09-organise-light"],
      ["/account/account", "11-account-light"],
      ["/account/data", "12-data-light"],
    ]) {
      await page.goto(route);
      await page.waitForLoadState("networkidle");
      await capture(page, name);
      await expectAccessible(page, `${name}`);
    }
    await page.goto("/account/appearance");
    await page.getByRole("radio", { name: /Dark/ }).check();
    await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  });

  for (const outcome of ["resume", "cancel", "expired", "repeat", "network"]) {
    test(`passkey finish deadline: ${outcome}`, async ({ page }) => {
      const { client, authenticatorId } = await virtualPasskey(page);
      let creations = 0;
      client.on("WebAuthn.credentialAdded", () => creations++);
      const finishes: string[] = [];
      let starts = 0;
      let confirmations = 0;
      page.on("request", (request) => {
        if (request.url().endsWith("/account/passkeys/begin")) starts++;
        if (request.url().endsWith("/account/reauthenticate")) confirmations++;
      });
      await page.route("**/api/v1/account/passkeys/finish", async (route) => {
        finishes.push(route.request().postData()!);
        if (outcome === "network") return route.abort();
        // Simulate the gate rejecting finish before consuming the challenge.
        if (finishes.length === 1 || outcome === "repeat") {
          return route.fulfill({
            status: 403,
            json: {
              code: "reauthentication_required",
              message: "Confirm your password to continue.",
            },
          });
        }
        if (outcome === "expired") {
          // Expired and already consumed challenges share this response.
          return route.fulfill({
            status: 400,
            json: {
              code: "passkey_challenge_expired",
              message: "That passkey request expired. Try again.",
            },
          });
        }
        await route.continue();
      });
      await page.goto("/account/security");
      await page.getByRole("button", { name: "Set up" }).first().click();
      const dialog = page.getByRole("dialog", { name: "Name this passkey" });
      const submit = dialog.getByRole("button", { name: "Continue" });
      await dialog.getByLabel("Passkey name").fill("Deadline key");
      await submit.click();
      const prompt = page.getByRole("dialog", { name: "Confirm it's you" });
      if (outcome === "cancel") {
        await prompt.getByRole("button", { name: "Cancel" }).click();
      } else if (outcome !== "network") {
        await expect(prompt).toBeVisible();
        if (outcome === "resume") {
          await prompt
            .getByLabel("Password", { exact: true })
            .fill("wrong password");
          await prompt
            .getByRole("button", { name: "Confirm", exact: true })
            .click();
          await expect(
            prompt.getByText(/username and password don't match/),
          ).toBeVisible();
          await expect(
            page.getByRole("dialog", { name: "Sign in to continue" }),
          ).toHaveCount(0);
          await expect(page.getByText("Passkey added")).toHaveCount(0);
          expect(finishes).toHaveLength(1);
          expect((await page.request.get("/api/v1/session")).status()).toBe(
            200,
          );
        }
        await prompt.getByLabel("Password", { exact: true }).fill(PASSWORD);
        await prompt
          .getByRole("button", { name: "Confirm", exact: true })
          .click();
      }
      const success = outcome === "resume";
      if (success) {
        await expect(
          page.getByText("Deadline key", { exact: true }),
        ).toBeVisible();
      } else {
        await expect(submit).toBeEnabled();
        await expect(page.getByText("Passkey added")).toHaveCount(0);
        if (outcome === "expired")
          await expect(
            dialog.getByText(/request expired. Try again/),
          ).toBeVisible();
        if (outcome === "repeat")
          await expect(
            dialog.getByText("Confirm your password to continue."),
          ).toBeVisible();
      }
      await expect(prompt).toBeHidden();
      const confirmed = outcome !== "cancel" && outcome !== "network";
      const expectedAttempts = success ? 2 : 1;
      expect(confirmations).toBe(confirmed ? expectedAttempts : 0);
      expect(starts).toBe(1);
      expect(creations).toBe(1);
      expect(finishes).toHaveLength(confirmed ? 2 : 1);
      if (confirmed) expect(finishes[0] === finishes[1]).toBe(true);
      const { credentials } = await client.send("WebAuthn.getCredentials", {
        authenticatorId,
      });
      expect(credentials).toHaveLength(1);
      const session = await page.request.get("/api/v1/session");
      const { passkeys, csrfToken } = await session.json();
      expect(passkeys).toHaveLength(success ? 1 : 0);
      if (success) {
        expect(passkeys[0].name).toBe("Deadline key");
        // Restore the empty list for the following serial journeys.
        const removed = await page.request.delete(
          `/api/v1/account/passkeys/${passkeys[0].id}`,
          {
            headers: {
              Origin: new URL(session.url()).origin,
              "If-Match": `"${passkeys[0].generation}"`,
              "X-CSRF-Token": csrfToken,
            },
          },
        );
        expect(removed.ok()).toBe(true);
      }
    });
  }

  test("rejected registration leaves the passkey dialog ready to retry", async ({
    page,
  }) => {
    await virtualPasskey(page);
    await page.goto("/account/security");
    // Let the server reject a malformed test response for a real challenge.
    await page.route(
      "**/api/v1/account/passkeys/finish",
      (route) => {
        const body = route.request().postDataJSON();
        return route.continue({
          postData: JSON.stringify({ ...body, credential: {} }),
        });
      },
      { times: 1 },
    );
    await page.getByRole("button", { name: "Set up" }).first().click();
    const dialog = page.getByRole("dialog", { name: "Name this passkey" });
    await dialog.getByLabel("Passkey name").fill("Retry key");
    const submit = dialog.getByRole("button", { name: "Continue" });
    await submit.click();
    await expect(
      dialog.getByText("That passkey wasn't accepted."),
    ).toBeVisible();
    await expect(submit).toBeEnabled();
    await expect(
      page.getByRole("dialog", { name: "Sign in to continue" }),
    ).toHaveCount(0);
    await expect(page.getByText("Passkey added")).toHaveCount(0);
    const session = await page.request.get("/api/v1/session");
    expect(session.status()).toBe(200);
    expect((await session.json()).passkeys).toHaveLength(0);
    await submit.click();
    await page
      .getByRole("button", { name: "More actions for Retry key" })
      .click();
    await page.getByRole("menuitem", { name: "Remove" }).click();
    await page.getByRole("button", { name: "Remove passkey" }).click();
    await expect(page.getByText("No passkeys yet.")).toBeVisible();
  });

  test("logout storage error keeps the session visible until retry succeeds", async ({
    browser,
  }) => {
    const context = await browser.newContext({
      storageState: { cookies: [], origins: [] },
    });
    try {
      const page = await context.newPage();
      await page.goto("/sign-in");
      await page.getByLabel("Username").fill(USERNAME);
      await page.getByLabel("Password", { exact: true }).fill(PASSWORD);
      await page.getByRole("button", { name: "Sign in" }).click();
      const signOut = page.getByRole("button", {
        name: "Sign out",
        exact: true,
      });
      await expect(signOut).toBeVisible();
      // The HTTP tests inject the SQLite fault. Exercise its public response here.
      await page.route("**/api/v1/session", async (route) => {
        if (route.request().method() !== "DELETE") return route.continue();
        await route.fulfill({
          status: 500,
          json: {
            code: "internal_error",
            message: "Something went wrong on the server. Please try again.",
          },
        });
      });
      await signOut.click();
      await expect(page.getByText("You're still signed in")).toBeVisible();
      await expect(signOut).toBeVisible();
      expect((await page.request.get("/api/v1/session")).status()).toBe(200);
      await page.unroute("**/api/v1/session");
      await page.getByRole("button", { name: "Try again" }).click();
      await expect(page).toHaveURL(/\/sign-in$/);
      expect((await page.request.get("/api/v1/session")).status()).toBe(401);
    } finally {
      await context.close();
    }
  });

  test("management generations: rename, reload, remove and revoke", async ({
    page,
    browser,
  }) => {
    await virtualPasskey(page);
    await page.goto("/account/security");
    await page.getByRole("button", { name: "Set up" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("Passkey name").fill("Original key");
    await dialog.getByRole("button", { name: "Continue" }).click();
    const menu = (name: string) =>
      page.getByRole("button", { name: `More actions for ${name}` });
    await menu("Original key").click();
    await page.getByRole("menuitem", { name: "Rename" }).click();
    await dialog.getByLabel("Passkey name").fill("Renamed key");
    await dialog.getByRole("button", { name: "Save" }).click();
    await expect(menu("Renamed key")).toBeVisible();
    await page.reload();
    await menu("Renamed key").click();
    await page.getByRole("menuitem", { name: "Remove" }).click();
    await dialog.getByRole("button", { name: "Remove passkey" }).click();
    await expect(page.getByText("No passkeys yet.")).toBeVisible();

    const other = await browser.newContext({
      storageState: { cookies: [], origins: [] },
    });
    try {
      const login = await other.newPage();
      await login.goto("/sign-in");
      await login.getByLabel("Username").fill(USERNAME);
      await login.getByLabel("Password", { exact: true }).fill(PASSWORD);
      await login.getByRole("button", { name: "Sign in" }).click();
      await expect(
        login.getByRole("link", { name: "Items" }).first(),
      ).toBeVisible();
      await page.goto("/account/sign-in");
      const revoke = page.getByRole("button", { name: /^Sign out Chrome/ });
      await revoke.click();
      await expect(revoke).toHaveCount(0);
      expect((await other.request.get("/api/v1/session")).status()).toBe(401);
      expect((await page.request.get("/api/v1/session")).status()).toBe(200);
    } finally {
      await other.close();
    }
  });

  test("real revocation clears setup material and preserves a draft", async ({
    page,
    browser,
  }) => {
    const other = await browser.newContext({
      storageState: { cookies: [], origins: [] },
    });
    try {
      const security = await other.newPage();
      await security.goto("/sign-in");
      await security.getByLabel("Username").fill(USERNAME);
      await security.getByLabel("Password", { exact: true }).fill(PASSWORD);
      await security.getByRole("button", { name: "Sign in" }).click();
      await expect(
        security.getByRole("link", { name: "Items" }).first(),
      ).toBeVisible();
      await security.goto("/account/security");
      await security.getByRole("button", { name: "Set up" }).nth(1).click();
      const secret = security.getByRole("dialog").locator("code");
      await expect(secret).toBeVisible();
      const draft = await other.newPage();
      await draft.goto("/add/manual");
      const name = draft.getByLabel("Name");
      await name.fill("Unsaved after revocation");

      // Revoke just this second browser from the original signed-in account.
      const sessions = await other.request.get("/api/v1/sessions");
      const target = (await sessions.json()).find(
        (entry: { current: boolean }) => entry.current,
      );
      const account = await page.request.get("/api/v1/session");
      const revoked = await page.request.delete(
        `/api/v1/sessions/${target.id}`,
        {
          headers: {
            Origin: new URL(account.url()).origin,
            "X-CSRF-Token": (await account.json()).csrfToken,
            "If-Match": `"${target.generation}"`,
          },
        },
      );
      expect(revoked.status()).toBe(204);
      await security.getByLabel("6-digit code from the app").fill("000000");
      await security.getByRole("button", { name: "Verify" }).click();
      await draft.getByRole("button", { name: "Save item" }).click();
      const prompt = (tab: Page) =>
        tab.getByRole("dialog", { name: "Sign in to continue" });
      await expect(prompt(security)).toBeVisible();
      await expect(secret).toHaveCount(0);
      await expect(prompt(draft)).toBeVisible();
      await prompt(draft)
        .getByLabel("Password", { exact: true })
        .fill(PASSWORD);
      await prompt(draft).getByRole("button", { name: "Sign in" }).click();
      await expect(prompt(draft)).toBeHidden();
      await expect(name).toHaveValue("Unsaved after revocation");
      await name.clear();
    } finally {
      await other.close();
    }
  });

  test("optional authenticator: enrol, then sign-in requires the code", async ({
    page,
    browser,
  }) => {
    // Waits for a fresh 30-second authenticator code.
    test.setTimeout(TOTP_TEST_TIMEOUT_MS);
    await page.goto("/account/account");
    await capture(page, "11-account-dark");
    await expectAccessible(page, "account");
    await page.goto("/account/security");
    await capture(page, "11-security-dark");
    await page.getByRole("button", { name: "Set up" }).nth(1).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.locator("code")).toBeVisible();
    totpSecret = (await dialog.locator("code").textContent())!.replace(
      /\s/g,
      "",
    );
    await expectAccessible(page, "authenticator setup");
    await dialog
      .getByLabel("6-digit code from the app")
      .fill(await freshTotp());
    await dialog.getByRole("button", { name: "Verify" }).click();
    await expect(
      page.getByRole("heading", { name: /Save your recovery codes/i }),
    ).toBeVisible();
    await page.getByLabel(/saved these codes/i).check();
    await page.getByRole("button", { name: "Done" }).click();
    await expect(page.getByRole("button", { name: "Turn off" })).toBeVisible();

    // Enrollment rotated the cookie used by subsequent signed-in journeys.
    await page.context().storageState({ path: storageState });
    const fresh = await browser.newContext({
      storageState: { cookies: [], origins: [] },
    });
    const signIn = await fresh.newPage();
    await signIn.goto("/sign-in");
    await capture(signIn, "02-sign-in-dark");
    await expectAccessible(signIn, "sign in");
    await signIn.getByLabel("Username").fill(USERNAME);
    await signIn.getByLabel("Password", { exact: true }).fill(PASSWORD);
    await signIn.getByRole("button", { name: "Sign in" }).click();
    await expect(
      signIn.getByRole("heading", { name: /authenticator code/i }),
    ).toBeVisible();
    await signIn.getByLabel("Authenticator code").fill(await freshTotp());
    await signIn.getByRole("button", { name: "Verify" }).click();
    await expect(
      signIn.getByRole("link", { name: "Items" }).first(),
    ).toBeVisible();
    await expectRemovalNeedsFactor(signIn);
    await fresh.close();
  });

  test("passkey: add with a virtual authenticator, then sign in with it", async ({
    page,
    browser,
  }) => {
    const { client, authenticatorId, authenticatorOptions } =
      await virtualPasskey(page);
    await page.goto("/account/security");
    await page.getByRole("button", { name: "Set up" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("Passkey name").fill("E2E key");
    await dialog.getByRole("button", { name: "Continue" }).click();
    await expect(page.getByText("E2E key")).toBeVisible();
    const { credentials } = await client.send("WebAuthn.getCredentials", {
      authenticatorId,
    });
    expect(credentials.length).toBe(1);

    const fresh = await browser.newContext({
      storageState: { cookies: [], origins: [] },
    });
    const signIn = await fresh.newPage();
    const freshClient = await fresh.newCDPSession(signIn);
    await freshClient.send("WebAuthn.enable");
    const second = await freshClient.send("WebAuthn.addVirtualAuthenticator", {
      options: authenticatorOptions,
    });
    await freshClient.send("WebAuthn.addCredential", {
      authenticatorId: second.authenticatorId,
      credential: credentials[0],
    });
    await signIn.goto("/sign-in");
    await signIn.getByRole("button", { name: "Use passkey" }).click();
    await expect(
      signIn.getByRole("link", { name: "Items" }).first(),
    ).toBeVisible();
    await expectRemovalNeedsFactor(signIn);
    await fresh.close();
  });

  test("an expired session mid-save stays in place: Escape keeps the dialog, Start over works, the draft survives", async ({
    page,
  }) => {
    test.setTimeout(TOTP_TEST_TIMEOUT_MS);
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Draft that survives expiry");
    let expireOnce = true;
    await page.route("**/api/v1/items", async (route) => {
      if (route.request().method() === "POST" && expireOnce) {
        expireOnce = false;
        await route.fulfill({
          status: 401,
          contentType: "application/json",
          body: JSON.stringify({
            code: "unauthenticated",
            message: "Sign in again.",
          }),
        });
        return;
      }
      await route.continue();
    });
    await page.getByRole("button", { name: "Save item" }).click();
    const dialog = page.getByRole("dialog", { name: "Sign in to continue" });
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole("button", { name: "Close" })).toHaveCount(0);

    await dialog.getByLabel("Password", { exact: true }).fill(PASSWORD);
    await dialog.getByRole("button", { name: "Sign in" }).click();
    await expect(
      dialog.getByRole("button", { name: "Use a recovery code instead" }),
    ).toBeVisible();
    await dialog.getByRole("button", { name: "Start over" }).click();
    await dialog.getByLabel("Password", { exact: true }).fill(PASSWORD);
    await dialog.getByRole("button", { name: "Sign in" }).click();
    await dialog
      .getByLabel(/code/i)
      .first()
      .fill(await freshTotp());
    await dialog.getByRole("button", { name: "Verify" }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByLabel("Name")).toHaveValue(
      "Draft that survives expiry",
    );
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Draft that survives expiry" }),
    ).toBeVisible();
    await page.unroute("**/api/v1/items");
  });

  test("data: export, backup, recently deleted and the running version", async ({
    page,
  }) => {
    await page.goto("/account/data");
    // The test binary is built without a release tag.
    await expect(
      page.getByRole("heading", { name: "About Keeps" }),
    ).toBeVisible();
    await expect(page.getByText("Development build")).toBeVisible();
    await capture(page, "12-data-dark");
    await expectAccessible(page, "data");
    const about = "**/api/v1/about";
    await page.route(about, (route) =>
      route.fulfill({ json: { version: "0.2.0" } }),
    );
    await page.reload();
    await expect(page.getByText("0.2.0", { exact: true })).toBeVisible();
    await page.unroute(about);
    await page.goto("/items");
    await page
      .getByRole("button", { name: /^Actions for/ })
      .first()
      .click();
    await page.getByRole("menuitem", { name: "Move to trash" }).click();
    await expect(page.getByText("Moved to Recently deleted")).toBeVisible();
    await page.goto("/trash");
    await expect(
      page.getByRole("button", { name: "Restore" }).first(),
    ).toBeVisible();
    await capture(page, "17-trash-dark");
    await expectAccessible(page, "trash");
    await page.getByRole("button", { name: "Restore" }).first().click();
    await expect(page.getByText(/Restored/)).toBeVisible();
  });

  test("phone layout keeps search and add reachable", async ({ page }) => {
    await page.setViewportSize({ width: 375, height: 812 });
    await page.goto("/items");
    await expect(page.getByRole("link", { name: /Add item/ })).toBeVisible();
    await expect(
      page.getByRole("navigation", { name: "Main" }).last(),
    ).toBeVisible();
    const overflow = await page.evaluate(
      () =>
        document.documentElement.scrollWidth >
        document.documentElement.clientWidth,
    );
    expect(overflow).toBe(false);
    await capture(page, "mobile-items-dark");
    await page.goto("/add/manual");
    await capture(page, "mobile-add-manually-dark");
    await page.goto("/account/account");
    const accountOverflow = await page.evaluate(
      () =>
        document.documentElement.scrollWidth >
        document.documentElement.clientWidth,
    );
    expect(accountOverflow).toBe(false);
    await capture(page, "mobile-account-dark");
  });
});

test.describe("add to keeps button", () => {
  test.use({ storageState });

  test("the bookmark button reads the open shop page and opens the review", async ({
    page,
    context,
  }) => {
    await page.goto("/add/button");
    await capture(page, "add-button-setup-dark");
    await expectAccessible(page, "button setup");
    const bookmark = await page
      .getByText("Add to Keeps", { exact: true })
      .locator("xpath=ancestor-or-self::a")
      .getAttribute("href");
    expect(bookmark?.startsWith("javascript:")).toBe(true);

    await context.route("https://shop.example/**", (route) =>
      route.fulfill({
        contentType: "text/html",
        body: `<html><head><title>Sony BRAVIA 3 | Shop</title>
          <script type="application/ld+json">{"@context":"https://schema.org","@type":"Product","name":"Sony BRAVIA 3 55 inch","brand":{"@type":"Brand","name":"Sony"},"description":"A television.","offers":{"@type":"Offer","price":"599.00","priceCurrency":"GBP"}}</script>
          </head><body><h1>Sony BRAVIA 3</h1></body></html>`,
      }),
    );
    const shop = await context.newPage();
    await shop.goto("https://shop.example/tv/123");
    const keepsTab = context.waitForEvent("page");
    await shop.evaluate(
      decodeURIComponent(bookmark!.slice("javascript:".length)),
    );
    const review = await keepsTab;
    await expect(
      review.getByRole("heading", { name: "Review item" }),
    ).toBeVisible();
    await expect(
      review.getByRole("textbox", { name: /^Name/ }).first(),
    ).toHaveValue("Sony BRAVIA 3 55 inch");
    await expect(review.getByText("£599").first()).toBeVisible();
    await expect(review.getByText(/shop\.example/).first()).toBeVisible();
    await capture(review, "05-review-from-button-dark");
    await expectAccessible(review, "review from button");
    expect(review.url()).not.toContain("#");
  });

  test("a lost status check or a long wait looks at the same import again instead of starting another", async ({
    page,
    context,
  }) => {
    await page.goto("/add/button");
    const buttonLink = page
      .getByText("Add to Keeps", { exact: true })
      .locator("xpath=ancestor-or-self::a");
    await expect(buttonLink).toHaveAttribute("href", /^javascript:/);
    const bookmark = await buttonLink.getAttribute("href");
    await context.route("https://shop.example/**", (route) =>
      route.fulfill({
        contentType: "text/html",
        body: `<html><head><title>Desk fan | Shop</title>
          <script type="application/ld+json">{"@context":"https://schema.org","@type":"Product","name":"Quiet desk fan","offers":{"@type":"Offer","price":"39.00","priceCurrency":"GBP"}}</script>
          </head><body></body></html>`,
      }),
    );
    let importsStarted = 0;
    let statusChecks: "lose" | "queued" | "real" = "lose";
    await context.route("**/api/v1/imports**", async (route) => {
      const request = route.request();
      if (request.method() === "POST") {
        importsStarted++;
        await route.fallback();
        return;
      }
      if (request.method() !== "GET" || statusChecks === "real") {
        await route.fallback();
        return;
      }
      if (statusChecks === "lose") {
        statusChecks = "real";
        await route.abort("internetdisconnected");
        return;
      }
      // Answer as if the job were still waiting behind others.
      const response = await route.fetch();
      await route.fulfill({
        response,
        json: { ...(await response.json()), state: "queued" },
      });
    });
    const shop = await context.newPage();
    await shop.goto("https://shop.example/office/fan");
    const keepsTab = context.waitForEvent("page");
    await shop.evaluate(
      decodeURIComponent(bookmark!.slice("javascript:".length)),
    );
    const importPage = await keepsTab;
    const checkAgain = importPage.getByRole("button", { name: "Check again" });
    const review = importPage.getByRole("heading", { name: "Review item" });
    await expect(checkAgain).toBeVisible();
    await expect(importPage.getByText(/Couldn't reach Keeps/)).toBeVisible();
    await checkAgain.click();
    await expect(review).toBeVisible();
    await expect(
      importPage.getByRole("textbox", { name: /^Name/ }).first(),
    ).toHaveValue("Quiet desk fan");
    expect(importsStarted).toBe(1);

    // The same import, kept waiting past the page's own limit.
    await importPage.clock.install();
    statusChecks = "queued";
    await importPage.reload();
    await expect(
      importPage.getByText(/Getting details from shop\.example/),
    ).toBeVisible();
    await importPage.clock.fastForward("00:30");
    await expect(checkAgain).toBeVisible();
    await expect(
      importPage.getByText("Still getting the details"),
    ).toBeVisible();
    statusChecks = "real";
    await checkAgain.click();
    await expect(review).toBeVisible();
    expect(importsStarted).toBe(1);
  });

  test("history failure offers retry and distinguishes a successful empty response", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("History lamp");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "History lamp" }),
    ).toBeVisible();
    let calls = 0;
    await page.route("**/api/v1/items/*/history", (route) =>
      route.fulfill(
        ++calls === 1
          ? { status: 503, json: { code: "unavailable" } }
          : { json: [] },
      ),
    );
    await page.reload();
    await page.getByRole("button", { name: "History", exact: true }).click();
    const empty = page.getByText("No changes recorded yet.");
    await expect(page.getByText("Couldn't load history.")).toBeVisible();
    await expect(empty).toHaveCount(0);
    await page.getByRole("button", { name: "Try again", exact: true }).click();
    await expect(empty).toBeVisible();
    expect(calls).toBe(2);
    await page.unroute("**/api/v1/items/*/history");
    await reopenHistory(page);
  });

  for (const missing of [true, false]) {
    test(`offer review: ${missing ? "missing first seller" : "two sellers"}`, async ({
      page,
    }) => {
      const name = "Field Camera X1";
      const offers = [
        {
          "@type": "Offer",
          price: "499.00",
          priceCurrency: "EUR",
          seller: missing ? undefined : "Shop One",
        },
        {
          "@type": "Offer",
          price: "479",
          priceCurrency: "EUR",
          seller: { name: "Shop Two" },
          availability: "https://schema.org/OutOfStock",
        },
      ];
      const fragment = Buffer.from(
        JSON.stringify({
          url: "https://shop.example/camera",
          title: name,
          metaTags: [],
          structuredData: [
            JSON.stringify({ "@type": "Product", name, offers }),
          ],
        }),
      ).toString("base64url");
      await page.goto("/add/from-page#" + fragment);
      await page.getByRole("button", { name: "More details" }).click();
      const seller = page.getByLabel(/^Seller/);
      const paid = page.getByLabel("Price paid").first();
      await expect(seller).toHaveValue(missing ? "" : "Shop One");
      await expect(paid).toHaveValue("");
      const radios = page.getByRole("radio", { name: /Field Camera X1/ });
      await expect(radios).toHaveCount(2);
      await expect(radios.first()).toBeChecked();
      await expect(radios.first()).toHaveAccessibleName(
        missing ? /Unknown seller.*€499/ : /Shop One.*€499/,
      );
      await expect(radios.last()).toHaveAccessibleName(
        /Shop Two.*Out Of Stock.*€479/,
      );
      // Both the option and the read-only listing show the chosen price.
      await expect(page.getByText(/^€499/)).toHaveCount(2);
      await page.getByLabel(/^Brand/).fill("My camera brand");
      await radios.last().check();
      await expect(page.getByText(/^€479/)).toHaveCount(2);
      await expect(seller).toHaveValue("Shop Two");
      await expect(page.getByLabel(/^Brand/)).toHaveValue("My camera brand");
      await expect(paid).toHaveValue("");
      if (missing) await radios.first().check();
      await expect(seller).toHaveValue(missing ? "" : "Shop Two");
      await expect(paid).toHaveValue("");
      const saved = page.waitForResponse("**/api/v1/imports/*/save");
      await page.getByRole("button", { name: "Save item" }).click();
      const item = await (await saved).json();
      await expect(page).toHaveURL(new RegExp("/items/" + item.id + "$"));
      await page.reload();
      await expect(
        page.getByRole("heading", { name, exact: true }),
      ).toBeVisible();
      const stored = await (
        await page.request.get("/api/v1/items/" + item.id)
      ).json();
      await expect(
        page.getByText(missing ? /Listing price €499/ : /Listing price €479/),
      ).toBeVisible();
      for (const record of [item, stored]) {
        expect(record.seller).toBe(missing ? "" : "Shop Two");
        expect(record.listing.price).toEqual({
          amount: missing ? "499.00" : "479.00",
          currency: "EUR",
        });
        expect(record.pricePaid).toBeNull();
      }
    });
  }
  async function reviewLamp(page: Page, name: string) {
    const product = {
      "@type": "Product",
      name,
      brand: { "@type": "Brand", name: "Suggested" },
      offers: {
        "@type": "Offer",
        price: "49.00",
        priceCurrency: "GBP",
        seller: { "@type": "Organization", name: "North" },
      },
    };
    const fragment = Buffer.from(
      JSON.stringify({
        url: "https://shop.example/lamp",
        title: name,
        metaTags: [],
        structuredData: [JSON.stringify(product)],
      }),
    ).toString("base64url");
    await page.goto(`/add/from-page#${fragment}`);
    await expect(
      page.getByRole("heading", { name: "Review item" }),
    ).toBeVisible();
    await page.getByRole("button", { name: "More details" }).click();
    await expect(page.getByLabel(/^Seller/)).toHaveValue("North");
    const brand = page.getByLabel(/^Brand/);
    await expect(brand).toHaveValue("Suggested");
    await brand.fill("Corrected");
    const saved = page.waitForResponse("**/api/v1/imports/*/save");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name, exact: true }),
    ).toBeVisible();
    return (await saved).json();
  }

  async function reopenHistory(page: Page) {
    await page.reload();
    await page.getByRole("button", { name: "History", exact: true }).click();
    await expect(page.getByText("Item added", { exact: true })).toBeVisible();
    return page.getByRole("table", { name: "Current field sources" });
  }

  test("field origins: review, rename and shared seller correction survive reload", async ({
    page,
  }) => {
    const item = await reviewLamp(page, "Desk lamp");
    expect(item.listing.price.amount).toBe("49.00");
    expect(item.pricePaid).toBeNull();
    const sources = await reopenHistory(page);
    const name = sources.getByRole("row", { name: /^Name / });
    const brand = sources.getByRole("row", { name: /^Brand / });
    const seller = sources.getByRole("row", { name: /^Seller / });
    const imported = async (row: Locator) => {
      await expect(row).toContainText("Imported from shop.example");
      await expect(row.locator("time")).toHaveAttribute(
        "datetime",
        item.listing.retrievedAt,
      );
      await expect(row.locator("time")).toHaveText(/\d+:\d{2}/);
    };
    const manual = async (row: Locator) => {
      await expect(row.getByRole("cell")).toHaveText("Entered manually");
      await expect(row.locator("time")).toHaveCount(0);
    };
    await imported(name);
    await manual(brand);
    await imported(seller);
    await expect(sources.getByRole("row")).toHaveCount(3);
    await sources.evaluate((table) =>
      table.scrollIntoView({ block: "center" }),
    );
    await capture(page, "08-item-history-dark");
    await expectAccessible(page, "item history with field sources");

    await page.getByRole("button", { name: "Edit", exact: true }).click();
    await page.getByLabel(/^Name/).fill("Reading lamp");
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(
      page.getByRole("heading", { name: "Reading lamp" }),
    ).toBeVisible();
    await reopenHistory(page);
    await manual(name);
    await manual(brand);
    await imported(seller);

    const session = await page.request.get("/api/v1/session");
    const sibling = await page.request.post("/api/v1/items", {
      headers: {
        Origin: new URL(session.url()).origin,
        "X-CSRF-Token": (await session.json()).csrfToken,
      },
      data: {
        name: "Replacement shade",
        purchaseId: item.purchaseId,
        purchaseCreatedAt: item.purchaseCreatedAt,
        seller: "South",
      },
    });
    await expect(sibling).toBeOK();
    await reopenHistory(page);
    await manual(seller);
    await manual(name);
    await manual(brand);
  });

  test("field origins: legacy items show only known fields and available listing details", async ({
    page,
  }) => {
    const item = await reviewLamp(page, "Legacy lamp");
    // Keep the real listing and import revision but simulate an older item.
    let partial = false;
    await page.route(`**/api/v1/items/${item.id}`, async (route) => {
      const response = await route.fetch();
      const legacy = await response.json();
      await route.fulfill({
        response,
        json: partial
          ? {
              ...legacy,
              fieldSources: { name: "import", model: "user" },
              listing: null,
            }
          : { ...legacy, fieldSources: {} },
      });
    });
    const sources = await reopenHistory(page);
    await expect(page.getByText(/from import/)).toBeVisible();
    await expect(sources).toHaveCount(0);
    await expect(page.getByText("Entered manually")).toHaveCount(0);

    // An empty model had an entry on some older saves. The seller had none.
    partial = true;
    await reopenHistory(page);
    await expect(sources.getByRole("row")).toHaveCount(1);
    await expect(sources.getByRole("rowheader")).toHaveText("Name");
    await expect(sources.getByRole("cell")).toHaveText("Imported");
    await expect(sources.locator("time")).toHaveCount(0);
  });

  const productUrl = "https://shop.example/p/1";
  const reference = `Link: ${productUrl}`;

  async function switchToManual(page: Page, name: string, text: string) {
    // Exercise the real page importer without fetching any shop content.
    const fragment = Buffer.from(
      JSON.stringify({
        url: productUrl + "#private-fragment",
        title: name,
        metaTags: [],
        structuredData: [JSON.stringify({ "@type": "Product", name })],
      }),
    ).toString("base64url");
    await page.goto(`/add/from-page#${fragment}`);
    await expect(
      page.getByRole("heading", { name: "Review item" }),
    ).toBeVisible();
    const notes = page.getByLabel(/^Notes/);
    if (text) {
      await page.getByRole("button", { name: "More details" }).click();
      await notes.fill(text);
    }
    await page.getByRole("button", { name: "Add manually instead" }).click();
    await expect(
      page.getByRole("heading", { name: "Add item manually" }),
    ).toBeVisible();
    return notes;
  }

  async function saveAndReopen(page: Page, name: string, expected: string) {
    await page.reload();
    await expect(page.getByLabel(/^Notes/)).toHaveValue(expected);
    const created = page.waitForResponse("**/api/v1/items");
    await page.getByRole("button", { name: "Save item" }).click();
    const response = await created;
    expect(response.status()).toBe(201);
    expect(response.request().postDataJSON().notes).toBe(expected);
    expect(response.request().postData()).not.toContain("capture-only");
    const { id } = await response.json();
    await expect(page.getByRole("heading", { name })).toBeVisible();
    const read = page.waitForResponse(`**/api/v1/items/${id}`);
    await page.reload();
    expect(await (await read).json()).toMatchObject({
      notes: expected,
      sourceUrl: "",
      listing: null,
    });
    await expect(page.getByText(expected, { exact: true })).toBeVisible();
  }

  for (const [scenario, original, expected] of [
    [
      "typed notes",
      "Keep both lines\nCompare https://shop.example/p/10",
      `Keep both lines\nCompare https://shop.example/p/10\n${reference}`,
    ],
    ["blank notes", "", reference],
    [
      "existing URL",
      `See ${productUrl} for sizes`,
      `See ${productUrl} for sizes`,
    ],
  ]) {
    test(`source reference: fallback and refresh with ${scenario}`, async ({
      page,
    }) => {
      const name = `Lamp with ${scenario}`;
      const notes = await switchToManual(page, name, original);
      await expect(notes).toHaveValue(expected);
      await expect(notes).toBeVisible();
      await saveAndReopen(page, name, expected);
    });
  }

  test("source reference: deleting the link stays effective after refresh", async ({
    page,
  }) => {
    const name = "Lamp without a link";
    const notes = await switchToManual(page, name, "My notes");
    await expect(notes).toHaveValue(`My notes\n${reference}`);
    await notes.fill("My amended notes");
    await expect(page.getByText(productUrl, { exact: false })).toHaveCount(0);
    await saveAndReopen(page, name, "My amended notes");
  });

  for (const keep of [true, false]) {
    test(`source reference: full notes can be saved ${keep ? "with" : "without"} the link by choice`, async ({
      page,
    }) => {
      const name = keep ? "Lamp at the limit" : "Lamp with full notes";
      const full = "💡" + "x".repeat(9_999);
      const notes = await switchToManual(page, name, full);
      await page.reload();
      await expect(notes).toHaveValue(full);
      await expect(
        page.getByRole("button", { name: "Save item" }),
      ).toBeDisabled();
      const add = page.getByRole("button", { name: "Add link to notes" });
      await expect(add).toBeDisabled();
      if (keep) {
        // The server counts Unicode code points. Check one over and an exact fit.
        const exact = full.slice(0, -reference.length - 1);
        await notes.fill(exact + "x");
        await expect(add).toBeDisabled();
        await notes.fill(exact);
        await add.click();
        await saveAndReopen(page, name, `${exact}\n${reference}`);
      } else {
        await page
          .getByRole("button", { name: "Continue without link" })
          .click();
        await saveAndReopen(page, name, full);
      }
    });
  }

  for (const entry of ["bookmark", "pasted link"]) {
    test(`source reference: ${entry} survives a failed first draft read`, async ({
      page,
    }) => {
      const url = "https://Shop.Example:443/desk/lamp?colour=blue#capture-only";
      const sourceUrl = "https://shop.example/desk/lamp?colour=blue";
      await page.route("**/api/v1/imports/*", (route) =>
        route.request().method() === "GET"
          ? route.abort("internetdisconnected")
          : route.fallback(),
      );
      if (entry === "bookmark") {
        // The real page-start endpoint normalises the URL without fetching it.
        const snapshot = {
          url,
          title: "Desk lamp",
          metaTags: [{ key: "description", value: "capture-only metadata" }],
          structuredData: [],
        };
        const fragment = Buffer.from(JSON.stringify(snapshot)).toString(
          "base64url",
        );
        await page.goto(`/add/from-page#${fragment}`);
      } else {
        // A link import would otherwise contact the shop.
        await page.route("**/api/v1/imports", (route) =>
          route.fulfill({
            status: 202,
            json: { id: "desk-lamp", state: "queued", sourceUrl },
          }),
        );
        await page.goto("/add");
        await page.getByLabel("Product link").fill(url);
        await page.getByRole("button", { name: "Get details" }).click();
      }
      await expect(
        page.getByRole("button", { name: "Check again" }),
      ).toBeVisible();
      await page.getByRole("button", { name: "Add manually" }).click();
      const notes = page.getByLabel(/^Notes/);
      await expect(notes).toBeEditable();
      const expected = `Link: ${sourceUrl}`;
      await expect(notes).toHaveValue(expected);
      const name = `Lamp from ${entry}`;
      await page.getByLabel(/^Name/).fill(name);
      expect(
        await page.evaluate(() =>
          JSON.stringify([history.state, sessionStorage]),
        ),
      ).not.toContain("capture-only");
      await saveAndReopen(page, name, expected);
    });
  }

  for (const entry of ["bookmark", "pasted link"]) {
    test(`source reference: a rejected private ${entry} stays out of the manual draft`, async ({
      page,
    }) => {
      const url = "https://shop.example/invoice?token=capture-only";
      if (entry === "bookmark") {
        const fragment = Buffer.from(
          JSON.stringify({
            url,
            title: "Invoice",
            metaTags: [],
            structuredData: [],
          }),
        ).toString("base64url");
        await page.goto(`/add/from-page#${fragment}`);
        await expect(
          page.getByText(/couldn't check the page address/),
        ).toBeVisible();
        await page.getByRole("button", { name: "Enter it manually" }).click();
      } else {
        await page.goto("/add");
        await page.getByLabel("Product link").fill(url);
        await page.getByRole("button", { name: "Get details" }).click();
        await expect(page.getByText(/private invoice link/)).toBeVisible();
        await page.getByRole("button", { name: "Add manually" }).click();
      }
      await expect(
        page.getByRole("heading", { name: "Add item manually" }),
      ).toBeVisible();
      await page.getByRole("button", { name: "More details" }).click();
      const notes = page.getByLabel(/^Notes/);
      await expect(notes).toHaveValue("");
      expect(
        await page.evaluate(() =>
          JSON.stringify([history.state, sessionStorage]),
        ),
      ).not.toContain("capture-only");
      const name = `Manual item after refused ${entry}`;
      await page.getByLabel(/^Name/).fill(name);
      await notes.fill("Keep only this text");
      await saveAndReopen(page, name, "Keep only this text");
    });
  }

  test("a failed button capture can be retried after a refresh, or entered manually with its details", async ({
    page,
    context,
  }) => {
    await page.goto("/add/button");
    const buttonLink = page
      .getByText("Add to Keeps", { exact: true })
      .locator("xpath=ancestor-or-self::a");
    await expect(buttonLink).toHaveAttribute("href", /^javascript:/);
    const bookmark = await buttonLink.getAttribute("href");
    await context.route("https://shop.example/**", (route) =>
      route.fulfill({
        contentType: "text/html",
        body: `<html><head><title>Garden bench | Shop</title>
          <script type="application/ld+json">{"@context":"https://schema.org","@type":"Product","name":"Oak garden bench","offers":{"@type":"Offer","price":"149.00","priceCurrency":"GBP"}}</script>
          </head><body></body></html>`,
      }),
    );
    let failures = 3;
    await context.route("**/api/v1/imports/page", async (route) => {
      if (failures > 0) {
        failures--;
        await route.abort("internetdisconnected");
        return;
      }
      await route.continue();
    });
    const shop = await context.newPage();
    await shop.goto("https://shop.example/garden/bench");
    const keepsTab = context.waitForEvent("page");
    await shop.evaluate(
      decodeURIComponent(bookmark!.slice("javascript:".length)),
    );
    const capturePage = await keepsTab;
    await expect(
      capturePage.getByRole("button", { name: "Try again" }),
    ).toBeVisible();
    expect(capturePage.url()).not.toContain("#");

    await capturePage.reload();
    await expect(
      capturePage.getByRole("button", { name: "Try again" }),
    ).toBeVisible();
    await capturePage.getByRole("button", { name: "Try again" }).click();
    await expect(
      capturePage.getByRole("button", { name: "Enter it manually" }),
    ).toBeVisible();
    await capturePage
      .getByRole("button", { name: "Enter it manually" })
      .click();
    await expect(capturePage.getByLabel("Name")).toHaveValue(
      "Garden bench | Shop",
    );
    await expect(
      capturePage.getByText(/shop\.example\/garden\/bench/).first(),
    ).toBeVisible();

    await capturePage.goto("/add/from-page");
    await expect(
      capturePage.getByText(/couldn't read what the button sent/i),
    ).toBeVisible();
    await context.unroute("**/api/v1/imports/page");
  });

  test("long descriptions show eight lines, then Show more", async ({
    page,
  }) => {
    const description = Array.from(
      { length: 20 },
      (_, index) => `Line ${index + 1} of a long product description.`,
    ).join("\n");
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Television with a long description");
    await page.getByRole("button", { name: "More details" }).click();
    await page.getByLabel("Description").fill(description);
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Television with a long description" }),
    ).toBeVisible();
    const visibleLines = await page
      .getByText("Line 1 of a long product description.", { exact: false })
      .evaluate((element) => {
        const lineHeight = parseFloat(getComputedStyle(element).lineHeight);
        return Math.round(element.clientHeight / lineHeight);
      });
    expect(visibleLines).toBe(8);
    const showMore = page.getByRole("button", { name: "Show more" });
    await expect(showMore).toBeVisible();
    await showMore.click();
    await expect(
      page.getByRole("button", { name: "Show less" }),
    ).toHaveAttribute("aria-expanded", "true");
    await capture(page, "08-long-description-expanded-dark");
  });
});

test.describe("photos and documents", () => {
  test.use({ storageState });

  function coloredPng(red: number, green: number, blue: number) {
    // Builds a small valid PNG of one colour so each photo is distinguishable.
    const width = 8;
    const rows = [];
    for (let row = 0; row < width; row++) {
      rows.push(
        Buffer.from([
          0,
          ...Array.from({ length: width }, () => [red, green, blue]).flat(),
        ]),
      );
    }
    const raw = Buffer.concat(rows);
    const crcTable = Array.from({ length: 256 }, (_, n) => {
      let c = n;
      for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
      return c >>> 0;
    });
    const crc = (buffer: Buffer) => {
      let c = 0xffffffff;
      for (const byte of buffer) c = crcTable[(c ^ byte) & 0xff] ^ (c >>> 8);
      return (c ^ 0xffffffff) >>> 0;
    };
    const chunk = (type: string, data: Buffer) => {
      const length = Buffer.alloc(4);
      length.writeUInt32BE(data.length);
      const body = Buffer.concat([Buffer.from(type), data]);
      const checksum = Buffer.alloc(4);
      checksum.writeUInt32BE(crc(body));
      return Buffer.concat([length, body, checksum]);
    };
    const header = Buffer.alloc(13);
    header.writeUInt32BE(width, 0);
    header.writeUInt32BE(width, 4);
    header[8] = 8;
    header[9] = 2;
    return Buffer.concat([
      Buffer.from("\x89PNG\r\n\x1a\n", "binary"),
      chunk("IHDR", header),
      chunk("IDAT", deflateSync(raw)),
      chunk("IEND", Buffer.alloc(0)),
    ]);
  }

  // A PDF with one page per [width, height] in points, each showing text.
  function pdfWithPages(sizes: [number, number][], text: string) {
    const stream = `BT /F1 24 Tf 72 720 Td (${text}) Tj ET`;
    const pageObject = (index: number) => 4 + index * 2;
    const kids = sizes.map((_, index) => `${pageObject(index)} 0 R`);
    const objects = [
      "<< /Type /Catalog /Pages 2 0 R >>",
      `<< /Type /Pages /Kids [${kids.join(" ")}] /Count ${sizes.length} >>`,
      "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
      ...sizes.flatMap(([width, height], index) => [
        `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 ${width} ${height}] /Contents ${pageObject(index) + 1} 0 R /Resources << /Font << /F1 3 0 R >> >> >>`,
        `<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`,
      ]),
    ];
    let body = "%PDF-1.4\n";
    const offsets: number[] = [];
    objects.forEach((object, index) => {
      offsets.push(body.length);
      body += `${index + 1} 0 obj\n${object}\nendobj\n`;
    });
    const xref = body.length;
    body += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n${offsets.map((offset) => `${String(offset).padStart(10, "0")} 00000 n \n`).join("")}`;
    body += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF`;
    return Buffer.from(body, "binary");
  }

  function simplePdf(text: string) {
    return pdfWithPages([[612, 792]], text);
  }

  test("PDF bookmarks distinguish the preview limit from the file end", async ({
    page,
  }) => {
    const session = await page.request.get("/api/v1/session");
    const headers = {
      Origin: new URL(session.url()).origin,
      "X-CSRF-Token": (await session.json()).csrfToken,
    };
    // Short pages keep the real 100-canvas preview inexpensive.
    const upload = await page.request.post(
      "/api/v1/attachments?kind=document",
      {
        headers,
        multipart: {
          file: {
            name: "long.pdf",
            mimeType: "application/pdf",
            buffer: pdfWithPages(
              Array.from({ length: 101 }, (): [number, number] => [4096, 792]),
              "Long document",
            ),
          },
        },
      },
    );
    expect(upload.status()).toBe(201);
    const file = await upload.json();
    const created = await page.request.post("/api/v1/items", {
      headers,
      data: { name: "Long manual", attachmentIds: [file.id] },
    });
    expect(created.status()).toBe(201);
    const { id } = await created.json();
    const path = `/api/v1/attachments/${file.id}/bookmarks`;
    const marks = [
      { page: 100, label: "Preview" },
      { page: 101, label: "Appendix" },
      { page: 102, label: "Missing" },
    ];
    for (const data of marks) {
      expect((await page.request.post(path, { headers, data })).status()).toBe(
        201,
      );
    }
    const stored = async () => (await page.request.get(path)).json();
    const original = await stored();
    expect(original).toMatchObject(marks);
    await page.goto(`/items/${id}/documents`);
    await page.getByRole("button", { name: "View long.pdf" }).click();
    const viewer = page.getByRole("dialog");
    await expect(viewer.getByText("101 pages", { exact: true })).toBeVisible();
    await expect(viewer.locator("[data-page]")).toHaveCount(100);
    await expect(viewer.locator('[data-page="101"]')).toHaveCount(0);
    const jump = (n: number) =>
      viewer.getByRole("button", { name: new RegExp(`^Go to page ${n}:`) });
    const last = viewer.locator('[data-page="100"]');
    await expect(last).not.toBeInViewport();
    await jump(100).click();
    await expect(last).toBeInViewport();
    await expect(jump(101)).toBeDisabled();
    await expect(jump(102)).toBeDisabled();
    await expect(jump(101)).toHaveAccessibleDescription(
      "Download the PDF to view page 101.",
    );
    await expect(jump(102)).toHaveAccessibleDescription(
      "Page 102 is past the end of this PDF.",
    );
    await expect(
      viewer.getByText("Download the PDF to view page 101."),
    ).toBeVisible();
    await expect(
      viewer.getByText("Page 102 is past the end of this PDF."),
    ).toBeVisible();
    await expect(viewer.getByRole("link", { name: "Download" })).toBeVisible();
    expect(await stored()).toEqual(original);
    for (const label of ["Missing", "Appendix"]) {
      await viewer
        .getByRole("button", { name: `Remove bookmark ${label}` })
        .click();
      await expect(
        viewer.getByRole("button", { name: `Remove bookmark ${label}` }),
      ).toHaveCount(0);
    }
    expect(await stored()).toEqual([original[0]]);
  });

  test("deleted direct links and conflict reload stay read-only until restore", async ({
    page,
  }) => {
    const session = await page.request.get("/api/v1/session");
    const headers = {
      Origin: new URL(session.url()).origin,
      "X-CSRF-Token": (await session.json()).csrfToken,
    };
    const upload = await page.request.post(
      "/api/v1/attachments?kind=document",
      {
        headers,
        multipart: {
          file: {
            name: "retained.pdf",
            mimeType: "application/pdf",
            buffer: simplePdf("Keep this page"),
          },
        },
      },
    );
    expect(upload.status()).toBe(201);
    const file = await upload.json();
    expect(
      (
        await page.request.post(`/api/v1/attachments/${file.id}/bookmarks`, {
          headers,
          data: { page: 1, label: "Original" },
        })
      ).status(),
    ).toBe(201);
    const created = await page.request.post("/api/v1/items", {
      headers,
      data: {
        name: "Retained camera",
        attachmentIds: [file.id],
        quantity: 2,
        notes: "Keep these notes",
      },
    });
    expect(created.status()).toBe(201);
    const { id } = await created.json();
    const url = `/items/${id}`;
    const edit = page.getByRole("button", { name: "Edit", exact: true });
    const restore = page.getByRole("button", { name: "Restore", exact: true });
    const uploads = page.locator('input[type="file"]');
    for (const [kind, data] of [
      ["parts", { name: "Lens cap" }],
      ["units", { label: "Left camera" }],
    ] as const) {
      expect(
        (
          await page.request.post(`/api/v1${url}/${kind}`, { headers, data })
        ).status(),
      ).toBe(201);
    }
    await page.goto(url);
    await edit.click();
    await page.getByLabel(/^Name/).fill("Stale change");
    expect(
      (await page.request.delete("/api/v1" + url, { headers })).status(),
    ).toBe(204);
    await page.getByRole("button", { name: "Save changes" }).click();
    await page.getByRole("button", { name: "Reload" }).click();
    for (const target of [null, url, url + "/documents"]) {
      if (target) await page.goto(target);
      await expect(restore).toBeVisible();
      await expect(page.getByText("Keep these notes")).toBeVisible();
      await expect(
        page.getByRole("button", {
          name: /^(Edit|Save changes|Use mine|Add |Item actions)/,
        }),
      ).toHaveCount(0);
      await expect(uploads).toHaveCount(0);
      if (target === url) {
        await expect(page.getByText("Lens cap", { exact: true })).toBeVisible();
        await expect(
          page.getByText("Left camera", { exact: true }),
        ).toBeVisible();
        await expect(
          page.getByRole("button", {
            name: /^(Edit|Remove|Add a part|Identify a unit)/,
          }),
        ).toHaveCount(0);
      }
    }
    const actions = page.getByRole("button", {
      name: "Actions for retained.pdf",
    });
    await expect(actions).toHaveCount(0);
    await page.getByRole("button", { name: "View retained.pdf" }).click();
    await expect(
      page.getByRole("button", { name: "Go to page 1: Original" }),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: /Remove bookmark/ }),
    ).toHaveCount(0);
    await expect(page.getByLabel("Name for this page")).toHaveCount(0);
    await page.keyboard.press("Escape");
    await restore.click();
    await expect(actions).toBeVisible();
    await expect(uploads.first()).toBeAttached();
    await page.goto(url);
    await expect(edit).toBeVisible();
    await expect(uploads.first()).toBeAttached();
    expect(
      (await page.request.delete("/api/v1" + url, { headers })).status(),
    ).toBe(204);
    expect(
      (await page.request.delete(`/api/v1/trash/${id}`, { headers })).status(),
    ).toBe(204);
    await page.reload();
    await expect(
      page.getByRole("heading", { name: "Item not found" }),
    ).toBeVisible();
    await expect(page.getByText("Keep these notes")).toHaveCount(0);
    await expect(restore).toHaveCount(0);
  });

  for (const view of ["detail", "documents"]) {
    test(`committed upload: ${view} retries only the list after a failed refresh`, async ({
      page,
    }) => {
      const file = {
        name: "proof.pdf",
        mimeType: "application/pdf",
        buffer: simplePdf("proof"),
      };
      await page.goto("/add/manual");
      const name = "Proof " + view;
      await page.getByLabel("Name").fill(name);
      await page
        .getByLabel(/Add a manual or other document/)
        .setInputFiles(file);
      await expect(page.locator('[data-status="done"]')).toBeVisible();
      await page.getByRole("button", { name: "Remove proof.pdf" }).click();
      const saved = page.waitForResponse("**/api/v1/items");
      await page.getByRole("button", { name: "Save item" }).click();
      await expect(
        page.getByRole("heading", { name, exact: true }),
      ).toBeVisible();
      const response = await saved;
      expect(response.request().postDataJSON().attachmentIds).toEqual([]);
      const item = await response.json();
      expect(item.documents).toEqual([]);
      const path = `/api/v1/items/${item.id}`;
      if (view === "documents") await page.goto(`/items/${item.id}/documents`);
      const picker = page.getByLabel(
        view === "detail" ? /Add documents/ : /Upload receipt or invoice/,
      );
      await expect(picker).toBeAttached();
      let uploads = 0,
        links = 0,
        reads = 0;
      page.on("request", (request) => {
        if (
          request.method() === "POST" &&
          request.url().includes("/api/v1/attachments?")
        )
          uploads++;
      });
      let release!: () => void;
      const gate = new Promise<void>((resolve) => {
        release = resolve;
      });
      await page.route("**" + path + "/attachments", async (route) => {
        links++;
        await gate;
        await route.continue();
      });
      await page.route("**" + path, (route) =>
        ++reads === 1
          ? route.fulfill({ status: 503, json: { code: "maintenance" } })
          : route.continue(),
      );
      await picker.setInputFiles(file);
      const remove = page.getByRole("button", { name: "Remove proof.pdf" });
      try {
        await expect(page.locator('[data-status="linking"]')).toBeVisible();
        await expect(remove).toHaveCount(0);
      } finally {
        release();
      }
      await expect(page.getByText(/File linked, but/)).toBeVisible();
      await expect(remove).toHaveCount(0);
      await expect(page.getByText("No documents yet")).toHaveCount(0);
      const current = async () => (await page.request.get(path)).json();
      const committed = await current();
      expect(committed.documents).toMatchObject([{ filename: "proof.pdf" }]);
      let siblingId: number | undefined;
      if (view === "documents") {
        const session = await page.request.get("/api/v1/session");
        const sibling = await page.request.post("/api/v1/items", {
          headers: {
            Origin: new URL(session.url()).origin,
            "X-CSRF-Token": (await session.json()).csrfToken,
          },
          data: {
            name: "Shared proof",
            purchaseId: committed.purchaseId,
            purchaseCreatedAt: committed.purchaseCreatedAt,
          },
        });
        await expect(sibling).toBeOK();
        siblingId = (await sibling.json()).id;
      }
      await page.getByRole("button", { name: "Refresh files" }).click();
      await expect(page.locator("li[data-status]")).toHaveCount(0);
      await expect(page.getByText(/File linked, but/)).toHaveCount(0);
      if (view === "detail")
        await expect(page.getByText("1 file")).toBeVisible();
      else
        await expect(
          page.getByRole("button", { name: "View proof.pdf" }),
        ).toBeVisible();
      expect({ uploads, links, reads }).toEqual({
        uploads: 1,
        links: 1,
        reads: 2,
      });
      if (view === "documents") {
        const sibling = async () =>
          (await page.request.get(`/api/v1/items/${siblingId}`)).json();
        expect((await sibling()).documents[0].id).toBe(
          committed.documents[0].id,
        );
        await page
          .getByRole("button", { name: "Actions for proof.pdf" })
          .click();
        await page.getByRole("menuitem", { name: "Remove" }).click();
        const confirm = page.getByRole("dialog", {
          name: "Remove shared invoice?",
        });
        await expect(confirm).toBeVisible();
        expect((await current()).documents).toHaveLength(1);
        const removed = page.waitForResponse(
          (response) =>
            response.request().method() === "DELETE" &&
            response
              .url()
              .endsWith(path + "/attachments/" + committed.documents[0].id),
        );
        await confirm.getByRole("button", { name: "Remove" }).click();
        expect((await removed).status()).toBe(204);
        expect((await current()).documents).toEqual([]);
        expect((await sibling()).documents).toEqual([]);
      }
    });
  }

  test("a manual can be added from a card under the photos, when creating an item and when editing it", async ({
    page,
  }) => {
    const card = (title: string) => page.locator("label", { hasText: title });
    const expectUnder = async (upper: Locator, lower: Locator) => {
      const above = await upper.boundingBox();
      const below = await lower.boundingBox();
      if (!above || !below) {
        throw new Error("an upload card is not on the page");
      }
      expect(below.y).toBeGreaterThanOrEqual(above.y + above.height);
      expect(Math.abs(below.x - above.x)).toBeLessThan(2);
    };

    await page.goto("/add/manual");
    await page.getByLabel(/^Name/).fill("Router with its manual");
    await expectUnder(
      card("Add a photo"),
      card("Add a manual or other document"),
    );
    await page.getByLabel(/Add a manual or other document/).setInputFiles({
      name: "router-manual.pdf",
      mimeType: "application/pdf",
      buffer: simplePdf("Router manual"),
    });
    await expect(page.getByText("router-manual.pdf")).toBeVisible();
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Router with its manual" }),
    ).toBeVisible();
    const itemId = new URL(page.url()).pathname.split("/").pop();
    await expect(page.getByText("1 file")).toBeVisible();

    await expectUnder(card("Add a photo"), card("Add documents"));
    await page.getByRole("button", { name: "Edit" }).first().click();
    const refreshed = page.waitForResponse(`**/api/v1/items/${itemId}`);
    await page.getByLabel(/Add documents/).setInputFiles({
      name: "router-warranty.pdf",
      mimeType: "application/pdf",
      buffer: simplePdf("Router warranty"),
    });
    expect((await (await refreshed).json()).documents).toHaveLength(2);
    await expect(page.getByText("router-warranty.pdf")).toHaveCount(0);
    await page.getByRole("button", { name: "Cancel" }).click();
    await expect(page.getByText("2 files")).toBeVisible();

    const saved = await (
      await page.request.get(`/api/v1/items/${itemId}`)
    ).json();
    const documents = saved.documents
      .map(
        (document: { kind: string; filename: string }) =>
          `${document.kind} ${document.filename}`,
      )
      .sort();
    expect(documents).toEqual([
      "document router-manual.pdf",
      "document router-warranty.pdf",
    ]);
  });

  test("several photos: thumbnails while adding, swipe and arrows, full-size viewer", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Bookshelf with three photos");
    await page
      .locator('input[type="file"]')
      .first()
      .setInputFiles([
        {
          name: "red.png",
          mimeType: "image/png",
          buffer: coloredPng(200, 40, 40),
        },
        {
          name: "green.png",
          mimeType: "image/png",
          buffer: coloredPng(40, 200, 40),
        },
        {
          name: "blue.png",
          mimeType: "image/png",
          buffer: coloredPng(40, 40, 200),
        },
      ]);
    await expect(page.locator('img[src*="variant=thumbnail"]')).toHaveCount(3);
    await capture(page, "07-add-several-photos-dark");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Bookshelf with three photos" }),
    ).toBeVisible();

    const counter = page
      .locator('[aria-live="polite"]')
      .filter({ hasText: /of 3/ })
      .first();
    await expect(counter).toHaveText("1 of 3");
    await page.getByRole("button", { name: "Next photo" }).click();
    await expect(counter).toHaveText("2 of 3");
    await page
      .locator('[class*="photoTrack"]')
      .evaluate((track) =>
        track.scrollTo({ left: track.clientWidth * 2, behavior: "instant" }),
      );
    await expect(counter).toHaveText("3 of 3");
    await capture(page, "08-gallery-dark");

    await page
      .getByRole("button", { name: /View full size — Photo 3 of 3/ })
      .click();
    const viewer = page.getByRole("dialog", { name: "Photo viewer" });
    await expect(viewer).toBeVisible();
    await expect(viewer.getByText("3 of 3")).toBeVisible();
    await page.keyboard.press("ArrowLeft");
    await expect(viewer.getByText("2 of 3")).toBeVisible();
    await capture(page, "08-photo-viewer");
    await expectAccessible(page, "photo viewer");
    await page.keyboard.press("Escape");
    await expect(viewer).toBeHidden();

    await page
      .locator('input[type="file"]')
      .first()
      .setInputFiles({
        name: "extra.png",
        mimeType: "image/png",
        buffer: coloredPng(220, 200, 40),
      });
    await expect(
      page.locator('[aria-live="polite"]').filter({ hasText: /of 4/ }).first(),
    ).toHaveText(/ of 4$/);
  });

  test("a receipt added later that uploaded but was not added can be added again without re-uploading, and counts as a receipt", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Kettle with a late receipt");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Kettle with a late receipt" }),
    ).toBeVisible();
    await page.goto(new URL("documents", page.url() + "/").pathname);

    let uploads = 0;
    page.on("request", (request) => {
      if (
        request.method() === "POST" &&
        request.url().includes("/api/v1/attachments?")
      ) {
        uploads++;
      }
    });
    let failNextLink = true;
    await page.route("**/api/v1/items/*/attachments", async (route) => {
      if (route.request().method() === "POST" && failNextLink) {
        failNextLink = false;
        await route.fulfill({
          status: 503,
          contentType: "application/json",
          body: JSON.stringify({
            code: "maintenance",
            message: "Keeps is busy. Try again in a minute.",
          }),
        });
        return;
      }
      await route.continue();
    });

    await page
      .locator('input[type="file"]')
      .nth(1)
      .setInputFiles({
        name: "kettle-receipt.pdf",
        mimeType: "application/pdf",
        buffer: simplePdf("Kettle receipt"),
      });
    await expect(
      page.getByText("Keeps is busy. Try again in a minute."),
    ).toBeVisible();
    await page
      .getByRole("button", { name: "Retry kettle-receipt.pdf" })
      .click();
    await expect(
      page.getByRole("button", { name: "View kettle-receipt.pdf" }),
    ).toBeVisible();
    expect(uploads).toBe(1);
    await page.goto("/items?hasReceipt=1");
    await expect(page.getByText("Kettle with a late receipt")).toBeVisible();
    await page.unroute("**/api/v1/items/*/attachments");
  });

  test("documents load page by page, and a failed page can be retried", async ({
    page,
  }) => {
    const entry = (id: number, filename: string) => ({
      id,
      kind: "document",
      filename,
      mediaType: "application/pdf",
      sizeBytes: 1000,
      createdAt: "2026-01-01T00:00:00Z",
      hasPreview: false,
      shared: false,
      itemId: id,
      itemName: `Item ${id}`,
    });
    let failNextPage = true;
    await page.route("**/api/v1/documents?*", async (route) => {
      const cursor = new URL(route.request().url()).searchParams.get("cursor");
      if (!cursor) {
        await route.fulfill({
          json: {
            documents: [entry(1, "first-page.pdf")],
            total: 2,
            nextCursor: "page-2",
          },
        });
        return;
      }
      if (failNextPage) {
        failNextPage = false;
        await route.fulfill({
          status: 503,
          json: {
            code: "maintenance",
            message: "Keeps is busy. Try again in a minute.",
          },
        });
        return;
      }
      await route.fulfill({
        json: { documents: [entry(2, "second-page.pdf")], total: 2 },
      });
    });
    await page.goto("/documents");
    await expect(page.getByText("first-page.pdf")).toBeVisible();
    await expect(page.getByText("Showing 1 of 2")).toBeVisible();
    await page.getByRole("button", { name: "Load more" }).click();
    await expect(
      page.getByText("Keeps is busy. Try again in a minute."),
    ).toBeVisible();
    await page.getByRole("button", { name: "Try loading more again" }).click();
    await expect(page.getByText("second-page.pdf")).toBeVisible();
    await expect(page.getByText("first-page.pdf")).toBeVisible();
    await expect(
      page.getByRole("button", { name: /Load more|Try loading more/ }),
    ).toHaveCount(0);
    await page.unroute("**/api/v1/documents?*");
  });

  test("documents open inside Keeps: a PDF is drawn on the page", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Washing machine with invoice");
    await page
      .locator('input[type="file"]')
      .nth(1)
      .setInputFiles({
        name: "washing-machine-invoice.pdf",
        mimeType: "application/pdf",
        buffer: simplePdf("Invoice 42 - Washing machine"),
      });
    await expect(page.getByText("washing-machine-invoice.pdf")).toBeVisible();
    await page.getByRole("button", { name: "Save item" }).click();
    await action(page, "Documents").click();
    await page
      .getByRole("button", { name: "View washing-machine-invoice.pdf" })
      .click();
    const viewer = page.getByRole("dialog", {
      name: "washing-machine-invoice.pdf",
    });
    await expect(viewer.getByText("1 page")).toBeVisible({ timeout: 15_000 });
    const firstPage = viewer.getByRole("region", { name: "Page 1" });
    await expect(firstPage).toContainText("Invoice 42 - Washing machine");
    const pageCanvas = firstPage.locator("canvas");
    await expect(pageCanvas).toBeVisible();
    await expect
      .poll(() =>
        pageCanvas.evaluate((canvas: HTMLCanvasElement) => {
          const context = canvas.getContext("2d");
          if (!context || canvas.width === 0) return 0;
          const pixels = context.getImageData(
            0,
            0,
            canvas.width,
            canvas.height,
          ).data;
          let dark = 0;
          for (let index = 0; index < pixels.length; index += 4)
            if (pixels[index] < 100) dark++;
          return dark;
        }),
      )
      .toBeGreaterThan(50);
    await capture(page, "10-document-viewer-dark");
    await expectAccessible(page, "document viewer");
    await viewer.getByRole("button", { name: "Zoom in" }).click();
    await expect(viewer.getByText("125%")).toBeVisible();
    await viewer.getByLabel("Name for this page").fill("Invoice total");
    await viewer.getByRole("button", { name: "Mark page 1" }).click();
    await expect(
      viewer.getByRole("button", { name: "Go to page 1: Invoice total" }),
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(viewer).toBeHidden();
    await page
      .getByRole("button", { name: "View washing-machine-invoice.pdf" })
      .click();
    await expect(
      viewer.getByRole("button", { name: "Go to page 1: Invoice total" }),
    ).toBeVisible();
    await viewer
      .getByRole("button", { name: "Remove bookmark Invoice total" })
      .click();
    await expect(
      viewer.getByRole("button", { name: "Go to page 1: Invoice total" }),
    ).toHaveCount(0);
    await page.keyboard.press("Escape");
  });

  for (const pdf of [false, true]) {
    test(`sharing cancellation: ${pdf ? "last PDF page" : "single image"}`, async ({
      page,
    }) => {
      const file = pdf
        ? {
            name: "pair.pdf",
            mimeType: "application/pdf",
            buffer: pdfWithPages(
              [
                [612, 792],
                [612, 792],
              ],
              "Two pages",
            ),
          }
        : pngFile("single.png");
      const count = pdf ? 2 : 1;
      await page.goto("/add/manual");
      await page.getByLabel(/^Name/).fill(file.name);
      await page
        .getByLabel(/Add a manual or other document/)
        .setInputFiles(file);
      await expect(page.locator('[data-status="done"]')).toBeVisible();
      await page.getByRole("button", { name: "Save item" }).click();
      await expect(
        page.getByRole("heading", { name: file.name, exact: true }),
      ).toBeVisible();
      await page.goto(new URL("documents", page.url() + "/").pathname);
      const open = page.getByRole("button", {
        name: "Create a sharing copy of " + file.name,
      });
      const dialog = page.getByRole("dialog");
      const download = dialog.getByRole("button", {
        name: "Download sharing copy",
      });
      const preview = dialog.getByRole("img", { name: "Page " + count });
      const downloads: string[] = [];
      const errors: string[] = [];
      page.on("download", (file) => downloads.push(file.suggestedFilename()));
      page.on("pageerror", (err) => errors.push(err.message));
      await open.click();
      await expect(preview).toBeVisible();
      await preview.scrollIntoViewIfNeeded();
      const bounds = (await preview.boundingBox())!;
      await page.mouse.move(
        bounds.x + bounds.width * 0.2,
        bounds.y + bounds.height * 0.2,
      );
      await page.mouse.down();
      await page.mouse.move(
        bounds.x + bounds.width * 0.4,
        bounds.y + bounds.height * 0.4,
      );
      await page.mouse.up();
      const undo = dialog.getByRole("button", {
        name: "Uncover the last area",
      });
      await expect(undo).toBeEnabled();

      // Delay only the final real JPEG callback. The temporary canvas is
      // cleared when encoding settles, so no timeout is needed after release.
      const gate = await page.evaluateHandle((last) => {
        const encode = HTMLCanvasElement.prototype.toBlob;
        let encoded = 0;
        let releasedPixels = () => false;
        let release: (() => void) | undefined;
        let clicks = 0;
        document.addEventListener(
          "click",
          (event) => {
            if (
              event.target instanceof HTMLAnchorElement &&
              event.target.download
            )
              clicks++;
          },
          true,
        );
        HTMLCanvasElement.prototype.toBlob = function (
          callback,
          type,
          quality,
        ) {
          if (type !== "image/jpeg" || ++encoded !== last)
            return encode.call(this, callback, type, quality);
          HTMLCanvasElement.prototype.toBlob = encode;
          encode.call(
            this,
            (blob) => {
              releasedPixels = () => this.width === 0 && this.height === 0;
              release = () => callback(blob);
            },
            type,
            quality,
          );
        };
        return {
          held: () => !!release,
          release: () => release!(),
          done: () => releasedPixels(),
          clicks: () => clicks,
        };
      }, count);
      await download.click();
      await expect.poll(() => gate.evaluate((g) => g.held())).toBe(true);
      await expect(dialog.getByRole("checkbox")).toHaveCount(count);
      const locked = await dialog
        .getByRole("checkbox")
        .evaluateAll((inputs) =>
          inputs.every((input) => input.matches(":disabled")),
        );
      const undoLocked = await undo.isDisabled();
      await dialog.getByRole("button", { name: "Cancel" }).click();
      await expect(dialog).toHaveCount(0);
      await gate.evaluate((g) => g.release());
      await expect.poll(() => gate.evaluate((g) => g.done())).toBe(true);
      expect(await gate.evaluate((g) => g.clicks())).toBe(0);
      expect(downloads).toEqual([]);
      expect(errors).toEqual([]);
      await expect(page.getByRole("alert")).toHaveCount(0);
      expect(locked && undoLocked).toBe(true);

      await open.click();
      await expect(preview).toBeVisible();
      const completed = page.waitForEvent("download");
      await download.click();
      expect(await (await completed).failure()).toBeNull();
      expect(downloads).toEqual([
        pdf ? "pair (sharing copy).pdf" : "single (sharing copy).jpg",
      ]);
      expect(await gate.evaluate((g) => g.clicks())).toBe(1);
      expect(errors).toEqual([]);
    });
  }

  test("an interrupted cover is dropped and a transparent photo looks the same in the copy", async ({
    page,
  }) => {
    // 40×40 RGBA PNG: transparent, with an opaque white mark top-left and an
    // opaque red block on the right half.
    const size = 40;
    const pixelFor = (mark: boolean, red: boolean) => {
      if (mark) return [255, 255, 255, 255];
      if (red) return [220, 0, 0, 255];
      return [0, 0, 0, 0];
    };
    const rows: Buffer[] = [];
    for (let y = 0; y < size; y++) {
      const row = [0];
      for (let x = 0; x < size; x++) {
        const mark = x >= 4 && x < 14 && y >= 4 && y < 14;
        const red = x >= size / 2;
        row.push(...pixelFor(mark, red));
      }
      rows.push(Buffer.from(row));
    }
    const crcTable = Array.from({ length: 256 }, (_, n) => {
      let c = n;
      for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
      return c >>> 0;
    });
    const crc = (buffer: Buffer) => {
      let c = 0xffffffff;
      for (const byte of buffer) c = crcTable[(c ^ byte) & 0xff] ^ (c >>> 8);
      return (c ^ 0xffffffff) >>> 0;
    };
    const chunk = (type: string, data: Buffer) => {
      const length = Buffer.alloc(4);
      length.writeUInt32BE(data.length);
      const body = Buffer.concat([Buffer.from(type), data]);
      const checksum = Buffer.alloc(4);
      checksum.writeUInt32BE(crc(body));
      return Buffer.concat([length, body, checksum]);
    };
    const header = Buffer.alloc(13);
    header.writeUInt32BE(size, 0);
    header.writeUInt32BE(size, 4);
    header[8] = 8;
    header[9] = 6;
    const png = Buffer.concat([
      Buffer.from("\x89PNG\r\n\x1a\n", "binary"),
      chunk("IHDR", header),
      chunk("IDAT", deflateSync(Buffer.concat(rows))),
      chunk("IEND", Buffer.alloc(0)),
    ]);

    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Transparent label check");
    await page.locator('input[type="file"]').nth(1).setInputFiles({
      name: "transparent.png",
      mimeType: "image/png",
      buffer: png,
    });
    await expect(page.getByText("transparent.png")).toBeVisible();
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Transparent label check" }),
    ).toBeVisible();
    await page.goto(new URL("documents", page.url() + "/").pathname);
    await page
      .getByRole("button", { name: "Create a sharing copy of transparent.png" })
      .click();
    const dialog = page.getByRole("dialog", {
      name: "Sharing copy of transparent.png",
    });
    const canvas = dialog.getByRole("img", { name: "Page 1" });
    await expect(canvas).toBeVisible();
    const download = dialog.getByRole("button", {
      name: "Download sharing copy",
    });

    const pointer = (type: string, x: number, y: number) =>
      canvas.evaluate(
        (element, event) => {
          const bounds = element.getBoundingClientRect();
          element.dispatchEvent(
            new PointerEvent(event.type, {
              bubbles: true,
              pointerId: 7,
              clientX: bounds.left + bounds.width * event.x,
              clientY: bounds.top + bounds.height * event.y,
            }),
          );
        },
        { type, x, y },
      );
    const previewAt = (x: number, y: number) =>
      canvas.evaluate(
        (element, point) => {
          const surface = element as HTMLCanvasElement;
          const context = surface.getContext("2d")!;
          return Array.from(
            context
              .getImageData(
                Math.floor(surface.width * point.x),
                Math.floor(surface.height * point.y),
                1,
                1,
              )
              .data.slice(0, 3),
          );
        },
        { x, y },
      );
    await pointer("pointerdown", 0.6, 0.2);
    await pointer("pointermove", 0.95, 0.9);
    await expect(download).toBeDisabled();
    expect(Math.max(...(await previewAt(0.8, 0.5)))).toBeLessThan(40);
    await pointer("pointercancel", 0.95, 0.9);
    await expect(download).toBeEnabled();
    await expect(dialog.getByText("0 areas covered")).toBeVisible();
    const previewRed = await previewAt(0.8, 0.5);
    const previewClear = await previewAt(0.2, 0.8);
    expect(previewRed[0]).toBeGreaterThan(180);
    expect(Math.min(...previewClear)).toBeGreaterThan(240);

    const downloadPromise = page.waitForEvent("download");
    await download.click();
    const file = await downloadPromise;
    const copyPath = path.join(dataDirectory, file.suggestedFilename());
    await file.saveAs(copyPath);
    const decoded = await page.evaluate(async (encoded) => {
      const binary = Uint8Array.from(atob(encoded), (character) =>
        character.charCodeAt(0),
      );
      const bitmap = await createImageBitmap(
        new Blob([binary], { type: "image/jpeg" }),
      );
      const surface = new OffscreenCanvas(bitmap.width, bitmap.height);
      const context = surface.getContext("2d")!;
      context.drawImage(bitmap, 0, 0);
      const at = (x: number, y: number) =>
        Array.from(
          context
            .getImageData(
              Math.floor(bitmap.width * x),
              Math.floor(bitmap.height * y),
              1,
              1,
            )
            .data.slice(0, 3),
        );
      return { red: at(0.8, 0.5), clear: at(0.2, 0.8), mark: at(0.22, 0.22) };
    }, readFileSync(copyPath).toString("base64"));
    expect(decoded.red[0]).toBeGreaterThan(180);
    expect(decoded.red[1]).toBeLessThan(60);
    expect(Math.min(...decoded.clear)).toBeGreaterThan(215);
    expect(Math.min(...decoded.mark)).toBeGreaterThan(215);
    await dialog.getByRole("button", { name: "Cancel" }).click();
  });

  test("a sharing copy hides what was covered and carries nothing but pixels", async ({
    page,
  }) => {
    await page.goto("/documents");
    await page
      .getByRole("button", {
        name: "Create a sharing copy of washing-machine-invoice.pdf",
      })
      .click();
    const dialog = page.getByRole("dialog", {
      name: "Sharing copy of washing-machine-invoice.pdf",
    });
    const canvas = dialog.getByRole("img", { name: "Page 1" });
    await expect(canvas).toBeVisible();
    await expect(dialog.getByText("0 areas covered")).toBeVisible();
    const bounds = (await canvas.boundingBox())!;
    await page.mouse.move(
      bounds.x + bounds.width * 0.05,
      bounds.y + bounds.height * 0.05,
    );
    await page.mouse.down();
    await page.mouse.move(
      bounds.x + bounds.width * 0.95,
      bounds.y + bounds.height * 0.3,
      { steps: 5 },
    );
    await page.mouse.up();
    await expect(dialog.getByText("1 area covered")).toBeVisible();
    await capture(page, "10-sharing-copy-dark");
    await expectAccessible(page, "sharing copy");

    const downloadPromise = page.waitForEvent("download");
    await dialog.getByRole("button", { name: "Download sharing copy" }).click();
    const download = await downloadPromise;
    expect(download.suggestedFilename()).toBe(
      "washing-machine-invoice (sharing copy).pdf",
    );
    const copyPath = path.join(dataDirectory, download.suggestedFilename());
    await download.saveAs(copyPath);
    const bytes = readFileSync(copyPath);
    const text = bytes.toString("latin1");
    expect(text.startsWith("%PDF-1.4")).toBe(true);
    expect(text).toContain("/DCTDecode");
    for (const forbidden of [
      "Invoice 42",
      "/Font",
      "/JavaScript",
      "/JS",
      "/Info",
      "/EmbeddedFile",
      "/OCProperties",
    ]) {
      expect(text).not.toContain(forbidden);
    }

    const start =
      text.indexOf("stream\n", text.indexOf("/DCTDecode")) + "stream\n".length;
    const end = text.indexOf("\nendstream", start);
    const jpeg = bytes.subarray(start, end).toString("base64");
    const samples = await page.evaluate(async (encoded) => {
      const binary = Uint8Array.from(atob(encoded), (character) =>
        character.charCodeAt(0),
      );
      const bitmap = await createImageBitmap(
        new Blob([binary], { type: "image/jpeg" }),
      );
      const surface = new OffscreenCanvas(bitmap.width, bitmap.height);
      const context = surface.getContext("2d")!;
      context.drawImage(bitmap, 0, 0);
      const at = (x: number, y: number) =>
        Array.from(
          context
            .getImageData(
              Math.floor(bitmap.width * x),
              Math.floor(bitmap.height * y),
              1,
              1,
            )
            .data.slice(0, 3),
        );
      return { covered: at(0.5, 0.1), uncovered: at(0.5, 0.8) };
    }, jpeg);
    expect(Math.max(...samples.covered)).toBeLessThan(40);
    expect(Math.min(...samples.uncovered)).toBeGreaterThan(215);

    await dialog.getByRole("button", { name: "Cancel" }).click();
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Sharing copy check");
    await page.locator('input[type="file"]').nth(1).setInputFiles(copyPath);
    await expect(page.getByText(download.suggestedFilename())).toBeVisible();
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Sharing copy check" }),
    ).toBeVisible();
    await page.goto(new URL("documents", page.url() + "/").pathname);
    await page
      .getByRole("button", { name: `View ${download.suggestedFilename()}` })
      .click();
    const viewer = page.getByRole("dialog", {
      name: download.suggestedFilename(),
    });
    await expect(viewer.getByText("1 page")).toBeVisible({ timeout: 15_000 });
    await page.keyboard.press("Escape");
  });

  test("a sharing copy takes only the pages that fit its size budget, and refuses a page too tall to draw", async ({
    page,
  }) => {
    // Over the per-page limit (1240 × 24800 pixels), though within the total.
    const tooTall: [number, number] = [100, 2000];
    // Each page fits on its own (1240 × 12400 pixels); five together don't.
    const long: [number, number] = [100, 1000];
    const pdf = (name: string, sizes: [number, number][]) => ({
      name,
      mimeType: "application/pdf",
      buffer: pdfWithPages(sizes, "Receipt"),
    });
    await page.goto("/add/manual");
    await page.getByLabel(/^Name/).fill("Thermal printer with long receipts");
    await page
      .getByLabel(/Add a manual or other document/)
      .setInputFiles([
        pdf("too-tall.pdf", [tooTall]),
        pdf("then-too-tall.pdf", [[612, 792], tooTall]),
        pdf("long-pages.pdf", [long, long, long, long, long]),
      ]);
    await expect(page.getByText("long-pages.pdf")).toBeVisible();
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Thermal printer with long receipts" }),
    ).toBeVisible();
    const open = async (filename: string) => {
      await page.goto("/documents");
      await page
        .getByRole("button", { name: `Create a sharing copy of ${filename}` })
        .click();
      return page.getByRole("dialog", {
        name: `Sharing copy of ${filename}`,
      });
    };

    let dialog = await open("too-tall.pdf");
    await expect(
      dialog.getByText(/pages are too large for a sharing copy/),
    ).toBeVisible();
    await expect(
      dialog.getByRole("button", { name: "Download sharing copy" }),
    ).toBeDisabled();
    await dialog.getByRole("button", { name: "Cancel" }).click();

    dialog = await open("then-too-tall.pdf");
    await expect(dialog.getByRole("img", { name: "Page 1" })).toBeVisible();
    await expect(
      dialog.getByText(
        "Only the first 1 of 2 pages can go into a sharing copy.",
      ),
    ).toBeVisible();
    await expect(dialog.getByRole("img", { name: "Page 2" })).toHaveCount(0);
    await dialog.getByRole("button", { name: "Cancel" }).click();

    dialog = await open("long-pages.pdf");
    await expect(dialog.getByRole("img", { name: "Page 4" })).toBeVisible();
    await expect(
      dialog.getByText(
        "Only the first 4 of 5 pages can go into a sharing copy.",
      ),
    ).toBeVisible();
    await expect(dialog.getByRole("img", { name: "Page 5" })).toHaveCount(0);
    const downloadPromise = page.waitForEvent("download");
    await dialog.getByRole("button", { name: "Download sharing copy" }).click();
    const download = await downloadPromise;
    const copyPath = path.join(dataDirectory, download.suggestedFilename());
    await download.saveAs(copyPath);
    const pageCount = readFileSync(copyPath)
      .toString("latin1")
      .match(/\/Type \/Page\b(?!s)/g);
    expect(pageCount).toHaveLength(4);
  });

  // Only the shop result is synthetic. The listing photo and the receipt
  // both go through the real upload handler before reaching the manual form.
  async function openAttachmentReview(page: Page) {
    const session = await page.request.get("/api/v1/session");
    const uploaded = await page.request.post("/api/v1/attachments?kind=photo", {
      headers: {
        Origin: new URL(session.url()).origin,
        "X-CSRF-Token": (await session.json()).csrfToken,
      },
      multipart: { file: pngFile("listing.png") },
    });
    await expect(uploaded).toBeOK();
    const photo = await uploaded.json();
    await page.route("**/api/v1/imports/with-files", (route) =>
      route.fulfill({
        json: {
          id: "with-files",
          state: "done",
          sourceUrl: "https://shop.example/speaker",
          sourceHost: "shop.example",
          images: [photo],
          candidates: [
            {
              name: "Speaker",
              brand: "",
              model: "",
              description: "",
              seller: "",
              imageIds: [photo.id],
            },
          ],
        },
      }),
    );
    await page.goto("/add/import/with-files");
    await expect(page.getByLabel("Keep this photo")).toBeChecked();
    return photo;
  }

  function draftReceipt(name: string) {
    return { name, mimeType: "application/pdf", buffer: simplePdf(name) };
  }

  test("draft attachments: remove, expire and replace without retyping", async ({
    page,
  }) => {
    await openAttachmentReview(page);
    const name = "Speaker with edited details";
    await page.getByLabel(/^Name/).fill(name);
    const invoice = "**/api/v1/attachments?kind=invoice";
    const receipt = page.waitForResponse(invoice);
    await page
      .getByLabel(/Upload invoice/)
      .setInputFiles(draftReceipt("old.pdf"));
    const old = await (await receipt).json();
    await page.getByRole("button", { name: "Add manually instead" }).click();
    const remove = (filename: string) =>
      page.getByRole("button", { name: `Remove ${filename}` });
    await expect(
      page.getByRole("heading", { name: "Add item manually" }),
    ).toBeVisible();
    await page.reload();
    await expect(remove("old.pdf")).toBeVisible();
    await remove("listing.png").click();
    await page.route(`**/api/v1/attachments/${old.id}/metadata`, (route) =>
      route.fulfill({ status: 404, json: { code: "not_found" } }),
    );
    await page.reload();
    await expect(
      page.getByText(/This file is no longer available/),
    ).toBeVisible();
    await expect(page.getByLabel(/^Name/)).toHaveValue(name);
    await expect(remove("listing.png")).toHaveCount(0);
    const save = page.getByRole("button", { name: "Save item" });
    await expect(save).toBeDisabled();
    await remove("old.pdf").click();
    const replacement = page.waitForResponse(invoice);
    await page
      .getByLabel(/Add an invoice/)
      .setInputFiles(draftReceipt("new.pdf"));
    const fresh = await (await replacement).json();
    const created = page.waitForResponse("**/api/v1/items");
    await save.click();
    const response = await created;
    expect(response.status()).toBe(201);
    expect(response.request().postDataJSON()).toMatchObject({
      attachmentIds: [fresh.id],
      attachmentTokens: [fresh.token],
    });
    expect(await response.json()).toMatchObject({
      name,
      photos: [],
      documents: [{ id: fresh.id, filename: "new.pdf" }],
    });
  });

  test("draft attachments: wait for retry and reject a reused photo ID on resume", async ({
    page,
  }) => {
    const photo = await openAttachmentReview(page);
    const handoff = page.getByRole("button", { name: "Add manually instead" });
    const pending = Promise.withResolvers<undefined>();
    await page.route(
      "**/api/v1/attachments?kind=invoice",
      async (route) => {
        await pending.promise;
        await route.fulfill({ status: 503, json: { message: "Try again" } });
      },
      { times: 1 },
    );
    await page
      .getByLabel(/Upload invoice/)
      .setInputFiles(draftReceipt("retry.pdf"));
    await expect(
      page.getByRole("button", { name: "Cancel upload of retry.pdf" }),
    ).toBeVisible();
    await expect(handoff).toBeDisabled();
    pending.resolve(undefined);
    const retry = page.getByRole("button", { name: "Retry retry.pdf" });
    await expect(retry).toBeVisible();
    await expect(handoff).toBeDisabled();
    await retry.click();
    await handoff.click();
    await expect(
      page.getByRole("heading", { name: "Add item manually" }),
    ).toBeVisible();
    // The replacement even has the same name and timestamp.
    await page.route(`**/api/v1/attachments/${photo.id}/metadata`, (route) =>
      route.fulfill({ json: { ...photo, token: "different-upload" } }),
    );
    await page.reload();
    await expect(
      page.getByText(/This file is no longer available/),
    ).toBeVisible();
    const save = page.getByRole("button", { name: "Save item" });
    await expect(save).toBeDisabled();
    await page.getByRole("button", { name: "Remove listing.png" }).click();
    const created = page.waitForResponse("**/api/v1/items");
    await save.click();
    const response = await created;
    expect(response.status()).toBe(201);
    expect(response.request().postDataJSON().attachmentIds).not.toContain(
      photo.id,
    );
    expect(await response.json()).toMatchObject({
      photos: [],
      documents: [{ filename: "retry.pdf" }],
    });
  });

  test("draft attachments: a rejected save keeps both photos and their order", async ({
    page,
  }) => {
    const listing = await openAttachmentReview(page);
    const upload = page.waitForResponse("**/api/v1/attachments?kind=photo");
    await page
      .getByLabel(/Add your own photos/)
      .setInputFiles(pngFile("mine.png"));
    const mine = await (await upload).json();
    await page.getByRole("button", { name: "Add manually instead" }).click();
    await page
      .getByRole("button", { name: "Use mine.png as the main photo" })
      .click();
    await expect(page.getByLabel(/^Notes/)).toBeVisible();
    await page.getByLabel(/^Notes/).fill("Keep the receipt separately");

    // A network failure during verification must retry the check, not upload
    // an empty file or discard the original reference.
    await page.route(
      `**/api/v1/attachments/${mine.id}/metadata`,
      (route) => route.fulfill({ status: 503, json: { code: "unavailable" } }),
      { times: 1 },
    );
    await page.reload();
    const save = page.getByRole("button", { name: "Save item" });
    await expect(save).toBeDisabled();
    await page.getByRole("button", { name: "Retry mine.png" }).click();
    await expect(
      page.getByRole("button", { name: "mine.png is the main photo" }),
    ).toBeVisible();

    // Model ID reuse after upload. The real save handler sees a token for
    // the previous receipt. Its metadata response still has the current one.
    await page.route("**/api/v1/attachments?kind=invoice", async (route) => {
      const response = await route.fetch();
      await route.fulfill({
        response,
        json: { ...(await response.json()), token: "previous-upload" },
      });
    });
    await page
      .getByLabel(/Add an invoice/)
      .setInputFiles(draftReceipt("expired.pdf"));
    const rejected = page.waitForResponse("**/api/v1/items");
    await save.click();
    const failed = await rejected;
    expect(failed.status()).toBe(400);
    expect((await failed.json()).code).toBe("attachment_not_found");
    await expect(
      page.getByText(/This file is no longer available/),
    ).toBeVisible();
    await expect(save).toBeDisabled();
    await page.getByRole("button", { name: "Remove expired.pdf" }).click();
    const retried = page.waitForResponse("**/api/v1/items");
    await save.click();
    const saved = await retried;
    expect(saved.status()).toBe(201);
    expect(saved.request().postDataJSON()).toMatchObject({
      attachmentIds: [mine.id, listing.id],
      attachmentTokens: [mine.token, listing.token],
    });
    expect(await saved.json()).toMatchObject({
      notes: "Keep the receipt separately",
      primaryPhotoId: mine.id,
      documents: [],
    });
  });

  test("draft attachments: an old draft cannot claim a live file by number", async ({
    page,
  }) => {
    const photo = await openAttachmentReview(page);
    await page.evaluate((id) => {
      sessionStorage.setItem(
        "keeps:manual-item-draft",
        JSON.stringify({
          version: 1,
          entry: "older-session",
          input: { name: "Kept from the old draft", attachmentIds: [id] },
          uploads: [{ id: 91, filename: "unverified.png", kind: "photo" }],
        }),
      );
    }, photo.id);
    await page.goto("/add/manual");
    await expect(
      page.getByText(/Some files from this draft could not be verified/),
    ).toBeVisible();
    await expect(
      page.getByText(/This file is no longer available/),
    ).toBeVisible();
    const save = page.getByRole("button", { name: "Save item" });
    await expect(save).toBeDisabled();
    await page.getByRole("button", { name: "Remove unverified.png" }).click();
    const created = page.waitForResponse("**/api/v1/items");
    await save.click();
    const response = await created;
    expect(response.status()).toBe(201);
    expect(response.request().postDataJSON().attachmentIds).toEqual([]);
    expect(await response.json()).toMatchObject({
      name: "Kept from the old draft",
      photos: [],
    });
  });

  const sharePurchase = "Add another item from this purchase";

  async function saveManualItem(page: Page, name: string) {
    await page.getByLabel("Name").fill(name);
    const created = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith("/api/v1/items"),
    );
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(page.getByRole("heading", { name })).toBeVisible();
    return (await created).json();
  }

  test("purchase sharing: both items show the same receipt and edited seller after reload", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByRole("button", { name: "More details" }).click();
    await page.getByLabel("Seller").fill("Gallery shop");
    const first = await saveManualItem(page, "Gallery print");
    expect(first.purchaseId).toBeGreaterThan(0);
    await page.getByRole("button", { name: "Item actions" }).click();
    await page.getByRole("menuitem", { name: sharePurchase }).click();
    await expect(
      page.getByText(/Same purchase as Gallery print/),
    ).toBeVisible();
    const second = await saveManualItem(page, "Gallery frame");
    expect(second.id).not.toBe(first.id);
    expect(second.purchaseId).toBe(first.purchaseId);

    // Attach a receipt to the second item and correct the seller on the first.
    const filename = "gallery-receipt.pdf";
    await page.goto(`/items/${second.id}/documents`);
    await page.getByLabel("Upload receipt or invoice").setInputFiles({
      name: filename,
      mimeType: "application/pdf",
      buffer: simplePdf("Gallery shop receipt"),
    });
    const receipt = page.getByRole("button", { name: `View ${filename}` });
    await expect(receipt).toBeVisible();
    await page.goto(`/items/${first.id}`);
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    await page.getByLabel("Seller").fill("City gallery");
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(page.getByText("City gallery", { exact: true })).toBeVisible();

    const receiptIds = new Set<number>();
    for (const [item, sibling] of [
      [first, second],
      [second, first],
    ]) {
      await page.goto(`/items/${item.id}`);
      await expect(
        page.getByText("City gallery", { exact: true }),
      ).toBeVisible();
      await expect(
        page.getByRole("link", { name: sibling.name }),
      ).toBeVisible();
      const saved = await (
        await page.request.get(`/api/v1/items/${item.id}`)
      ).json();
      expect(saved.purchaseId).toBe(first.purchaseId);
      expect(saved.documents).toMatchObject([
        { filename, kind: "invoice", shared: true },
      ]);
      expect(saved.documents[0].id).toBeGreaterThan(0);
      receiptIds.add(saved.documents[0].id);
      await page.goto(`/items/${item.id}/documents`);
      await expect(receipt).toBeVisible();
    }
    expect(receiptIds.size).toBe(1);
  });

  test("purchase sharing: an item with only a name or price offers no purchase to join", async ({
    page,
  }) => {
    for (const price of ["", "37"]) {
      await page.goto("/add/manual");
      if (price) {
        await page.getByLabel("Price paid").first().fill(price);
      }
      const saved = await saveManualItem(
        page,
        price ? "Priced easel" : "Unpriced easel",
      );
      expect(saved.purchaseId).toBe(0);
      expect(Boolean(saved.pricePaid)).toBe(Boolean(price));
      await page.getByRole("button", { name: "Item actions" }).click();
      await expect(
        page.getByRole("menuitem", { name: "Move to trash" }),
      ).toBeVisible();
      await expect(
        page.getByRole("menuitem", { name: sharePurchase }),
      ).toHaveCount(0);
    }
  });

  test("purchase sharing: a receipt alone establishes a purchase and a resumed draft shows the link", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page
      .locator('input[type="file"]')
      .nth(1)
      .setInputFiles({
        name: "light-receipt.pdf",
        mimeType: "application/pdf",
        buffer: simplePdf("Light receipt"),
      });
    const original = await saveManualItem(page, "Wall light");
    expect(original.purchaseId).toBeGreaterThan(0);
    await page.getByRole("button", { name: "Item actions" }).click();
    await page.getByRole("menuitem", { name: sharePurchase }).click();
    await page.getByLabel("Name").fill("Lamp shade");
    // A fresh visit resumes the stored input without the router's source name.
    await page.goto("/add/manual");
    await expect(page.getByLabel("Name")).toHaveValue("Lamp shade");
    await expect(page.getByText(/These items will share/)).toBeVisible();
    const joined = await saveManualItem(page, "Lamp shade");
    expect(joined.purchaseId).toBe(original.purchaseId);
    expect(joined.documents[0].id).toBe(original.documents[0].id);
  });

  test("purchase sharing: a legacy handover with a name and zero ID makes no promise", async ({
    page,
  }) => {
    await page.goto("/items");
    await page.evaluate(() => {
      const usr = { purchaseItemName: "Old lamp", purchaseId: 0 };
      history.replaceState({ ...history.state, usr }, "", "/add/manual");
    });
    await page.reload();
    await expect(
      page.getByRole("button", { name: "Continue without sharing" }),
    ).toBeVisible();
    await expect(
      page.getByText(/Same purchase as|These items will share/),
    ).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Save item" }),
    ).toBeDisabled();
  });

  test("purchase sharing: a stale draft cannot join a replacement or save separately without consent", async ({
    page,
  }) => {
    await page.goto("/add/manual");
    await page.getByRole("button", { name: "More details" }).click();
    await page.getByLabel("Seller").fill("Original supplier");
    const source = await saveManualItem(page, "Desk base");
    await page.getByRole("button", { name: "Item actions" }).click();
    await page.getByRole("menuitem", { name: sharePurchase }).click();
    const name = "Separate desk top";
    await page.getByLabel("Name").fill(name);
    await page.getByRole("button", { name: "More details" }).click();
    await page.getByLabel("Seller").fill("Edited supplier");
    await page
      .locator('input[type="file"]')
      .first()
      .setInputFiles(pngFile("desk-top.png"));
    const photo = page.getByRole("button", { name: "Remove desk-top.png" });
    await expect(photo).toBeVisible();
    await page.reload();
    await expect(page.getByText(/Same purchase as Desk base/)).toBeVisible();

    // Another client purges the sole owner, then SQLite reuses its purchase number.
    const replacement = await page.evaluate(async (id) => {
      const session = await (await fetch("/api/v1/session")).json();
      const headers = {
        "X-CSRF-Token": session.csrfToken,
        "Content-Type": "application/json",
      };
      for (const group of ["items", "trash"]) {
        const result = await fetch(`/api/v1/${group}/${id}`, {
          method: "DELETE",
          headers,
        });
        if (!result.ok) throw new Error(`Purge failed: ${result.status}`);
      }
      const result = await fetch("/api/v1/items", {
        method: "POST",
        headers,
        body: JSON.stringify({
          name: "Spare desk",
          seller: "Unrelated supplier",
        }),
      });
      return result.json();
    }, source.id);
    expect(replacement.purchaseId).toBe(source.purchaseId);
    const submissions: number[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "POST" &&
        request.url().endsWith("/api/v1/items")
      ) {
        submissions.push(request.postDataJSON().purchaseId);
      }
    });
    const save = page.getByRole("button", { name: "Save item" });
    const rejected = page.waitForResponse("**/api/v1/items");
    await save.click();
    const response = await rejected;
    expect(response.status()).toBe(404);
    expect((await response.json()).code).toBe("purchase_not_found");
    const detach = page.getByRole("button", {
      name: "Continue without sharing",
    });
    await expect(detach).toBeVisible();
    await expect(page.getByText(/Same purchase as/)).toHaveCount(0);
    await expect(save).toBeDisabled();
    await page.reload();
    await detach.click();
    await page.reload();
    await expect(page.getByLabel("Name")).toHaveValue(name);
    await expect(photo).toBeVisible();
    await expect(detach).toHaveCount(0);
    await expect(page.getByText(/Same purchase as/)).toHaveCount(0);
    await page.getByRole("button", { name: "More details" }).click();
    await expect(page.getByLabel("Seller")).toHaveValue("Edited supplier");
    expect(submissions).toEqual([source.purchaseId]);
    const created = page.waitForResponse("**/api/v1/items");
    await save.click();
    const saved = await (await created).json();
    await expect(page.getByRole("heading", { name })).toBeVisible();
    expect(submissions).toEqual([source.purchaseId, 0]);
    expect(saved.purchaseId).toBeGreaterThan(0);
    expect(saved.purchaseId).not.toBe(replacement.purchaseId);
    expect(saved.photos).toMatchObject([{ filename: "desk-top.png" }]);
    const other = await (
      await page.request.get(`/api/v1/items/${replacement.id}`)
    ).json();
    expect(other.seller).toBe("Unrelated supplier");
    expect(other.sharedWith).toEqual([]);
  });

  test("trashing from a long list keeps every other item reachable, and Undo brings it back", async ({
    page,
  }) => {
    const prefix = "Boundary shelf";
    await page.goto("/items");
    await page.evaluate(
      async ({ prefix, count }) => {
        const session = await (await fetch("/api/v1/session")).json();
        for (let number = 1; number <= count; number++) {
          const response = await fetch("/api/v1/items", {
            method: "POST",
            headers: {
              "X-CSRF-Token": session.csrfToken,
              "Content-Type": "application/json",
            },
            body: JSON.stringify({
              name: `${prefix} ${String(number).padStart(2, "0")}`,
            }),
          });
          if (!response.ok) throw new Error(`seed ${response.status}`);
        }
      },
      { prefix, count: PAGE_SIZE + 1 },
    );
    const actions = page.getByRole("button", {
      name: new RegExp(`^Actions for ${prefix}`),
    });
    const loadMore = page.getByRole("button", { name: "Load more" });
    const everyName = async () => {
      while (await loadMore.isVisible()) {
        const shown = await actions.count();
        await loadMore.click();
        await expect(actions).not.toHaveCount(shown);
      }
      return actions.evaluateAll((buttons) =>
        buttons.map((button) => button.getAttribute("aria-label")),
      );
    };

    await page.goto(`/items?q=${encodeURIComponent(prefix)}`);
    await expect(actions).toHaveCount(PAGE_SIZE);
    const trashed = await actions.first().getAttribute("aria-label");
    await actions.first().click();
    await page.getByRole("menuitem", { name: "Move to trash" }).click();
    await expect(page.getByText("Moved to Recently deleted")).toBeVisible();
    await expect(actions).toHaveCount(PAGE_SIZE);
    const survivors = await everyName();
    expect(survivors).toHaveLength(PAGE_SIZE);
    expect(new Set(survivors).size).toBe(PAGE_SIZE);
    expect(survivors).not.toContain(trashed);

    await page.getByRole("button", { name: "Undo" }).click();
    await expect(loadMore).toBeVisible();
    const restored = await everyName();
    expect(new Set(restored).size).toBe(PAGE_SIZE + 1);
    expect(restored).toContain(trashed);
  });
});

/** Every stored file written after `since`, so a test can take them away. */
function blobsWrittenAfter(since: number) {
  const root = path.join(dataDirectory, "blobs");
  return readdirSync(root, { recursive: true, encoding: "utf8" })
    .map((name) => path.join(root, name))
    .filter(
      (file) => statSync(file).isFile() && statSync(file).mtimeMs >= since,
    );
}

test.describe("incomplete backups", () => {
  test.use({ storageState });

  test("a backup missing a photo names it, and restore asks before using it", async ({
    page,
  }) => {
    const started = Date.now();
    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Lamp with a lost photo");
    await page
      .locator('input[type="file"]')
      .first()
      .setInputFiles(pngFile("lamp.png"));
    await expect(page.getByText("lamp.png")).toBeVisible();
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Lamp with a lost photo" }),
    ).toBeVisible();

    const aside = path.join(dataDirectory, "lost-blobs");
    mkdirSync(aside, { recursive: true });
    const moved = blobsWrittenAfter(started).map((file) => {
      const target = path.join(aside, path.basename(file));
      renameSync(file, target);
      return { file, target };
    });
    expect(moved.length).toBeGreaterThan(0);
    try {
      await page.goto("/account/data");
      await page.getByRole("button", { name: "Back up now" }).click();
      const dialog = page.getByRole("dialog");
      await dialog
        .getByLabel("Passphrase", { exact: true })
        .fill("e2e backup passphrase");
      await dialog
        .getByLabel("Type the passphrase again")
        .fill("e2e backup passphrase");
      await dialog.getByRole("button", { name: "Download backup" }).click();
      await expect(
        dialog.getByRole("heading", { name: "This backup is incomplete" }),
      ).toBeVisible();
      await expect(
        dialog.getByText(/lamp\.png .* Lamp with a lost photo/).first(),
      ).toBeVisible();
      await capture(page, "12-backup-incomplete-dark");
      await expectAccessible(page, "incomplete backup");
      const downloadPromise = page.waitForEvent("download");
      await dialog.getByRole("button", { name: "Download anyway" }).click();
      const download = await downloadPromise;
      const backupPath = path.join(
        dataDirectory,
        `incomplete-${download.suggestedFilename()}`,
      );
      await download.saveAs(backupPath);

      await page.getByRole("button", { name: "Restore", exact: true }).click();
      const restore = page.getByRole("dialog");
      await restore.locator('input[type="file"]').setInputFiles(backupPath);
      await restore
        .getByLabel("Backup passphrase")
        .fill("e2e backup passphrase");
      await restore.getByRole("button", { name: "Continue" }).click();
      await restore.getByRole("button", { name: "Replace my data" }).click();
      await expect(
        restore.getByRole("heading", {
          name: "This backup has missing or damaged files",
        }),
      ).toBeVisible({ timeout: 30_000 });
      await expect(restore.getByText(/lamp\.png/).first()).toBeVisible();
      await capture(page, "12-restore-incomplete-dark");
      await restore.getByRole("button", { name: "Cancel" }).click();
      await expect(restore).toBeHidden();
    } finally {
      for (const { file, target } of moved) {
        renameSync(target, file);
      }
    }
  });
});

test.describe("backup and restore through the browser", () => {
  test.use({ storageState });

  test("back up, add an item, restore the backup: the item is gone and everyone is signed out", async ({
    page,
  }) => {
    // Waits for a fresh 30-second authenticator code.
    test.setTimeout(TOTP_TEST_TIMEOUT_MS);
    await page.goto("/account/data");
    await page.getByRole("button", { name: "Back up now" }).click();
    const dialog = page.getByRole("dialog");
    await dialog
      .getByLabel("Passphrase", { exact: true })
      .fill("e2e backup passphrase");
    await dialog
      .getByLabel("Type the passphrase again")
      .fill("e2e backup passphrase");
    const downloadPromise = page.waitForEvent("download");
    await dialog
      .getByRole("button", { name: /Download|Back up/ })
      .last()
      .click();
    const download = await downloadPromise;
    expect(download.suggestedFilename()).toMatch(
      /^keeps-backup-.*\.keeps\.age$/,
    );
    const backupPath = path.join(dataDirectory, download.suggestedFilename());
    await download.saveAs(backupPath);

    await page.goto("/add/manual");
    await page.getByLabel("Name").fill("Added after the backup");
    await page.getByRole("button", { name: "Save item" }).click();
    await expect(
      page.getByRole("heading", { name: "Added after the backup" }),
    ).toBeVisible();

    await page.goto("/account/data");
    await page.getByRole("button", { name: "Restore", exact: true }).click();
    const restore = page.getByRole("dialog");
    await restore.locator('input[type="file"]').setInputFiles(backupPath);
    await restore.getByLabel("Backup passphrase").fill("wrong passphrase");
    await restore.getByRole("button", { name: "Continue" }).click();
    await restore.getByRole("button", { name: "Replace my data" }).click();
    await expect(restore.getByText(/doesn't open this backup/i)).toBeVisible();
    await restore.getByLabel("Backup passphrase").fill("e2e backup passphrase");
    await restore.getByRole("button", { name: "Continue" }).click();
    await restore.getByRole("button", { name: "Replace my data" }).click();
    await expect(
      restore.getByRole("heading", { name: "Restore complete" }),
    ).toBeVisible({ timeout: 30_000 });
    await restore.getByRole("button", { name: "Sign in again" }).click();
    await expect(page).toHaveURL(/sign-in/);

    await page.getByLabel("Username").fill(USERNAME);
    await page.getByLabel("Password", { exact: true }).fill(PASSWORD);
    await page.getByRole("button", { name: "Sign in" }).click();
    await page
      .getByLabel(/code/i)
      .first()
      .fill(await freshTotp());
    await page.getByRole("button", { name: "Verify" }).click();
    await page.goto("/items?q=after");
    await expect(page.getByText("Added after the backup")).toHaveCount(0);
    await page.goto("/items?q=barista");
    await expect(
      page.getByText("Sage Barista Express Coffee Machine"),
    ).toBeVisible();
  });
});

test.describe("sign out", () => {
  test("sign out from the sidebar on any page, and a failed sign-out says so", async ({
    browser,
  }) => {
    test.setTimeout(TOTP_TEST_TIMEOUT_MS);
    const context = await browser.newContext({
      storageState: { cookies: [], origins: [] },
    });
    const page = await context.newPage();
    await page.goto("/sign-in");
    await page.getByLabel("Username").fill(USERNAME);
    await page.getByLabel("Password", { exact: true }).fill(PASSWORD);
    await page.getByRole("button", { name: "Sign in" }).click();
    await page
      .getByLabel(/code/i)
      .first()
      .fill(await freshTotp());
    await page.getByRole("button", { name: "Verify" }).click();
    await page.goto("/organise/rooms");
    let failSignOut = true;
    await page.route("**/api/v1/session", async (route) => {
      if (route.request().method() === "DELETE" && failSignOut) {
        failSignOut = false;
        await route.abort("internetdisconnected");
        return;
      }
      await route.continue();
    });
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page.getByText("You're still signed in")).toBeVisible();
    await expect(page).toHaveURL(/organise\/rooms/);
    await page.getByRole("button", { name: "Try again" }).click();
    await expect(page).toHaveURL(/sign-in/);
    await page.goto("/items");
    await expect(page).toHaveURL(/sign-in/);
    await context.close();
  });
});

// A run that stopped before its first screenshot must still report its real
// failure, not an error about the missing captures folder.
test.afterAll(() => {
  mkdirSync(capturesDirectory, { recursive: true });
  writeFileSync(
    path.join(capturesDirectory, "README.md"),
    `Screenshots captured by tests/e2e/journeys.spec.ts at 1280×944 (desktop) and 375×812 (mobile).\nCompare with UI-UX/Keeps_ Room-first home library-1.png panels using the numbers in each file name.\n`,
  );
});
