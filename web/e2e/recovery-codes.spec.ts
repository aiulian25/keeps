import { expect, test, type Page } from "@playwright/test";
import { SESSION_EXPIRED_EVENT } from "../src/api/client";

type Flow = "enrolment" | "regeneration";

// Only synthetic data reaches the browser. Record every API call from the
// issuance request onwards, including any accidental second rotation.
async function issue(
  page: Page,
  flow: Flow,
  failAt: "issuance" | "bootstrap" | "session",
) {
  const enrolling = flow === "enrolment";
  const issuance = enrolling
    ? "POST /account/totp/confirm"
    : "POST /account/recovery-codes";
  const codes = Array.from(
    { length: 10 },
    (_, index) => `fixture-${flow}-${index}`,
  );
  const requests: string[] = [];
  const held = Promise.withResolvers<number>();
  let failed = false;
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.slice("/api/v1".length);
    const call = `${request.method()} ${path}`;
    if (requests.length || call === issuance) {
      requests.push(call);
    }
    if (call === issuance) {
      if (failAt === "issuance") {
        return route.fulfill({
          status: 503,
          json: { message: "No codes issued." },
        });
      }
      return route.fulfill({
        headers: { "X-CSRF-Token": "rotated" },
        json: { recoveryCodes: codes },
      });
    }
    if (requests.length && !failed && path === `/${failAt}`) {
      failed = true;
      return route.fulfill({
        status: await held.promise,
        json: { message: "Refresh unavailable." },
      });
    }
    if (call === "GET /bootstrap") {
      return route.fulfill({
        json: { claimed: true, passkeysAvailable: false },
      });
    }
    if (call === "GET /session") {
      return route.fulfill({
        json: {
          username: "fixture",
          displayName: "Fixture",
          householdName: "Home",
          theme: "dark",
          currency: "GBP",
          csrfToken: requests.length ? "rotated" : "fixture",
          recentlyConfirmed: true,
          passkeysAvailable: false,
          passkeys: [],
          totpEnabled: !enrolling || requests.length > 0,
          recoveryCodesRemaining: requests.length ? codes.length : 3,
        },
      });
    }
    if (call === "POST /account/totp") {
      return route.fulfill({
        json: {
          secret: "EXAMPLE",
          qrCode:
            "data:image/svg+xml,<svg xmlns='http://www.w3.org/2000/svg'/>",
        },
      });
    }
    return route.fulfill({ status: 404, json: {} });
  });

  await page.goto("/account/security");
  if (enrolling) {
    await page
      .getByRole("listitem")
      .filter({ hasText: "6-digit code" })
      .getByRole("button", { name: "Set up" })
      .click();
    await page.getByLabel("6-digit code from the app").fill("000000");
    await page.getByRole("button", { name: "Verify" }).click();
  } else {
    await page.getByRole("button", { name: "New codes", exact: true }).click();
    await page.getByRole("button", { name: "Make new codes" }).click();
  }
  const dialog = page.getByRole("dialog", { name: "Save your recovery codes" });
  const list = dialog.locator("li code");
  const retry = dialog.getByRole("button", { name: "Retry refresh" });
  if (failAt !== "issuance") {
    // Prove the handoff works while the refresh is still pending, then
    // check the same codes are available after the 503.
    try {
      await expect(dialog).toBeVisible();
      await expect(list).toHaveText(codes);
    } finally {
      held.resolve(503);
    }
    await expect(retry).toBeVisible();
    await expect(list).toHaveText(codes);
  }
  return { dialog, list, retry, codes, requests, issuance };
}

for (const flow of ["enrolment", "regeneration"] as const) {
  for (const failAt of ["bootstrap", "session"] as const) {
    test(`${flow} keeps issued codes through a ${failAt} 503 and retries only refresh`, async ({
      page,
    }) => {
      const { dialog, list, retry, codes, requests, issuance } = await issue(
        page,
        flow,
        failAt,
      );
      const done = dialog.getByRole("button", { name: "Done" });
      await expect(done).toBeDisabled();
      await page.keyboard.press("Escape");
      await expect(list).toHaveText(codes);
      await dialog.getByLabel("I've saved these codes").check();
      await retry.click();
      await expect(retry).toBeHidden();
      await expect(list).toHaveText(codes);
      await expect(done).toBeEnabled();
      await done.click();
      await expect(dialog).toHaveCount(0);
      await expect(
        page.getByRole("button", { name: "Turn off" }),
      ).toBeEnabled();
      await expect(
        page.getByRole("button", { name: "Retry refresh" }),
      ).toHaveCount(0);
      await expect(page.getByText("10 of 10 left")).toBeVisible();
      await expect(page.getByText(/fixture-/)).toHaveCount(0);
      expect(requests).toEqual([
        issuance,
        "GET /bootstrap",
        ...(failAt === "session" ? ["GET /session"] : []),
        "GET /bootstrap",
        "GET /session",
      ]);
    });
  }

  test(`${flow} shows no codes when issuance fails`, async ({ page }) => {
    const { dialog, requests, issuance } = await issue(page, flow, "issuance");
    await expect(page.getByRole("alert")).toHaveText("No codes issued.");
    await expect(dialog).toHaveCount(0);
    expect(requests).toEqual([issuance]);
  });
}

test("acknowledgement clears codes even when account details still need a retry", async ({
  page,
}) => {
  let logged = false;
  page.on("console", (message) => {
    logged ||= message.text().includes("fixture-");
  });
  const { dialog, requests, issuance } = await issue(
    page,
    "enrolment",
    "session",
  );
  const stored = await page.evaluate(() =>
    [localStorage, sessionStorage].some((storage) =>
      JSON.stringify(storage).includes("fixture-"),
    ),
  );
  expect(stored).toBe(false);
  await dialog.getByLabel("I've saved these codes").check();
  await dialog.getByRole("button", { name: "Done" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByText(/fixture-/)).toHaveCount(0);
  await page.getByRole("button", { name: "Retry refresh" }).click();
  await expect(page.getByRole("button", { name: "Turn off" })).toBeEnabled();
  await expect(page.getByRole("button", { name: "Retry refresh" })).toHaveCount(
    0,
  );
  await expect(dialog).toHaveCount(0);
  await expect(page.getByText(/fixture-/)).toHaveCount(0);
  expect(requests.filter((call) => call.startsWith("POST"))).toEqual([
    issuance,
  ]);
  expect(logged).toBe(false);
});

test("after a failed refresh only the confirmed security details survive a tab change", async ({
  page,
}) => {
  const { dialog } = await issue(page, "enrolment", "bootstrap");
  await dialog.getByLabel("I've saved these codes").check();
  await dialog.getByRole("button", { name: "Done" }).click();
  await expect(page.getByRole("button", { name: "Turn off" })).toBeEnabled();
  await expect(
    page.getByRole("button", { name: "New codes", exact: true }),
  ).toBeEnabled();
  await page.getByRole("link", { name: "Appearance" }).click();
  await page.getByRole("link", { name: "Security" }).click();
  await expect(page.getByText("10 of 10 left")).toBeVisible();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByText(/fixture-/)).toHaveCount(0);
});

test("an expired session cannot redisplay codes after sign-in", async ({
  page,
}) => {
  const { dialog } = await issue(page, "regeneration", "bootstrap");
  await page.evaluate(
    (event) => window.dispatchEvent(new CustomEvent(event)),
    SESSION_EXPIRED_EVENT,
  );
  const signIn = page.getByRole("dialog", { name: "Sign in to continue" });
  await expect(signIn).toBeVisible();
  await expect(page.getByText(/fixture-/)).toHaveCount(0);
  await page.route("**/api/v1/sessions", (route) =>
    route.fulfill({ json: { signedIn: true } }),
  );
  await signIn.getByLabel("Password", { exact: true }).fill("fixture");
  await signIn.getByRole("button", { name: "Sign in" }).click();
  await expect(signIn).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "New codes", exact: true }),
  ).toBeEnabled();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByText(/fixture-/)).toHaveCount(0);
});

test("session exit on refresh removes unacknowledged codes", async ({
  page,
}) => {
  const { retry, dialog } = await issue(page, "regeneration", "bootstrap");
  await page.route("**/api/v1/session", (route) =>
    route.fulfill({ status: 401, json: { code: "unauthenticated" } }),
  );
  await retry.click();
  await expect(page).toHaveURL(/\/sign-in$/);
  await expect(dialog).toHaveCount(0);
  await expect(page.getByText(/fixture-/)).toHaveCount(0);
});

for (const flow of ["enrolment", "regeneration"] as const) {
  test(`${flow} uses the rotated CSRF value even if refresh fails`, async ({
    page,
  }) => {
    const { dialog, requests, issuance } = await issue(page, flow, "session");
    await dialog.getByLabel("I've saved these codes").check();
    await dialog.getByRole("button", { name: "Done" }).click();
    await page.getByRole("button", { name: "Turn off" }).click();
    const removal = page.getByRole("dialog");
    await removal.locator('input[autocomplete="one-time-code"]').fill("123456");
    const sent = page.waitForRequest(
      (request) =>
        request.method() === "DELETE" &&
        request.url().endsWith("/account/totp"),
    );
    await removal.getByRole("button", { name: "Turn off" }).click();
    expect((await sent).headers()["x-csrf-token"]).toBe("rotated");
    expect(requests.filter((call) => call === issuance)).toHaveLength(1);
  });
}
