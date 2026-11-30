import { expect, type Page, test } from "@playwright/test";

const user = {
	id: 2,
	isAdmin: false,
	name: "Test",
	email: "user@example.test",
	devices: 0,
	lists: 0,
	schedules: 0,
};
const password = "current-password-for-test";
const secret = "TESTSETUPKEY";
const codes = ["recovery-code-1", "recovery-code-2"];
const otp = "012345";
test.use({ viewport: { width: 360, height: 720 } });

async function expectPrivate(page: Page) {
	const saved = await page.evaluate(() =>
		JSON.stringify([localStorage, sessionStorage, location.href]),
	);
	for (const value of [password, secret, otp, ...codes])
		expect(saved).not.toContain(value);
}

test("password-gated setup, confirmation, and one-time recovery codes", async ({
	page,
	context,
}) => {
	let enabled = false;
	let setups = 0;
	await page.route("**/api/**", async (route) => {
		const req = route.request();
		const path = new URL(req.url()).pathname;
		if (path === "/api/auth/refresh")
			return route.fulfill({
				json: { user: { ...user, twoFactorEnabled: enabled } },
			});
		if (path === "/api/auth/2fa/setup") {
			setups++;
			expect(req.method()).toBe("POST");
			if (req.postDataJSON().password !== password)
				return route.fulfill({ status: 403 });
			return route.fulfill({
				json: { secret, otpauthUrl: `otpauth://totp/test?secret=${secret}` },
			});
		}
		if (path === "/api/auth/2fa/confirm") {
			expect(req.method()).toBe("POST");
			if (req.postDataJSON().code !== otp)
				return route.fulfill({ status: 403 });
			enabled = true;
			return route.fulfill({ json: { recoveryCodes: codes } });
		}
		if (path === "/api/auth/logout") return route.fulfill({ status: 204 });
		return route.fulfill({ status: 404 });
	});
	await page.goto("/settings");
	await page.getByRole("button", { name: "SET UP AUTHENTICATOR" }).click();
	const dialog = page.getByRole("dialog");
	await dialog.getByLabel("Current password").fill("wrong");
	await dialog.getByRole("button", { name: "GET SETUP KEY" }).click();
	await expect(dialog.getByRole("alert")).toContainText(
		"Password not accepted",
	);
	await dialog.getByLabel("Current password").fill(password);
	await dialog.getByRole("button", { name: "GET SETUP KEY" }).click();
	await expect(dialog.getByText(secret)).toBeVisible();
	await expect(dialog.locator('img, a[href^="otpauth:"]')).toHaveCount(0);
	await expectPrivate(page);
	await dialog.getByLabel("6-digit authenticator code").fill("111111");
	await dialog.getByRole("button", { name: "VERIFY AND ENABLE" }).click();
	await expect(dialog.getByRole("alert")).toContainText("Code not accepted");
	expect(enabled).toBe(false);
	await dialog.getByLabel("6-digit authenticator code").fill(otp);
	await dialog.getByRole("button", { name: "VERIFY AND ENABLE" }).click();
	await expect(dialog.getByLabel("Recovery codes")).toHaveValue(
		codes.join("\n"),
	);
	await expect(dialog.getByText(secret)).toHaveCount(0);
	await page.keyboard.press("Escape");
	await expect(dialog).toBeVisible();
	await context.grantPermissions(["clipboard-read", "clipboard-write"]);
	await dialog.getByRole("button", { name: "COPY RECOVERY CODES" }).click();
	await expect
		.poll(() => page.evaluate(() => navigator.clipboard.readText()))
		.toBe(codes.join("\n"));
	await expectPrivate(page);
	await dialog.getByRole("button", { name: /SAVED MY CODES/ }).click();
	await expect(page).toHaveURL(/\/auth\/signin$/);
	await expect(dialog).toHaveCount(0);
	expect(await page.evaluate(() => localStorage.getItem("user"))).toBeNull();
	await page.reload();
	await expect(page.getByLabel("Recovery codes")).toHaveCount(0);
	expect(setups).toBe(2);
});

test("disable requires current password and code; success signs out", async ({
	page,
}) => {
	await page.route("**/api/**", async (route) => {
		const req = route.request();
		if (req.url().endsWith("/auth/refresh"))
			return route.fulfill({
				json: { user: { ...user, twoFactorEnabled: true } },
			});
		if (req.url().endsWith("/2fa/disable")) {
			expect(req.method()).toBe("POST");
			expect(req.postDataJSON().password).toBe(password);
			return route.fulfill({
				status: req.postDataJSON().code === codes[0] ? 204 : 403,
			});
		}
		return route.fulfill({ status: 204 });
	});
	await page.goto("/settings");
	await page
		.getByRole("button", { name: "DISABLE TWO-FACTOR AUTHENTICATION" })
		.click();
	const dialog = page.getByRole("dialog");
	for (const code of ["invalid", codes[0] as string]) {
		await dialog.getByLabel("Current password").fill(password);
		await dialog.getByLabel("Authenticator or recovery code").fill(code);
		await dialog.getByRole("button", { name: "DISABLE", exact: true }).click();
		if (code === "invalid")
			await expect(dialog.getByRole("alert")).toContainText("not accepted");
	}
	await expect(page).toHaveURL(/\/auth\/signin$/);
	expect(await page.evaluate(() => localStorage.getItem("user"))).toBeNull();
	await expectPrivate(page);
});

for (const [label, requiredCode] of [
	["password only", ""],
	["authenticator", otp],
	["recovery", codes[0]],
] as const) {
	test(`sign in with ${label}`, async ({ page }) => {
		const attempts: (string | undefined)[] = [];
		const signedInUser = { ...user, twoFactorEnabled: !!requiredCode };
		await page.route("**/api/**", async (route) => {
			const req = route.request();
			if (req.url().endsWith("/auth/login")) {
				const body = req.postDataJSON();
				expect(body.email).toBe(user.email);
				expect(body.password).toBe(password);
				attempts.push(body.code);
				if (requiredCode && !body.code)
					return route.fulfill({ json: { requiresTwoFactor: true } });
				if (requiredCode && body.code !== requiredCode)
					return route.fulfill({ status: 401 });
				return route.fulfill({ json: { user: signedInUser } });
			}
			if (req.url().endsWith("/auth/refresh"))
				return route.fulfill({ json: { user: signedInUser } });
			return route.fulfill({ json: [] });
		});
		await page.goto("/auth/signin");
		await page.getByLabel("EMAIL", { exact: true }).fill(user.email);
		await page.getByLabel("PASSWORD", { exact: true }).fill(password);
		await page.getByRole("button", { name: "SIGN IN", exact: true }).click();
		if (requiredCode) {
			const field = page.getByLabel("Authenticator or recovery code");
			await expect(field).toBeVisible();
			expect(
				await page.evaluate(() => localStorage.getItem("user")),
			).toBeNull();
			await field.fill("wrong");
			await page.getByRole("button", { name: "VERIFY AND SIGN IN" }).click();
			await expect(page.getByRole("alert")).toContainText("Code not accepted");
			await expectPrivate(page);
			await field.fill(requiredCode);
			await page.getByRole("button", { name: "VERIFY AND SIGN IN" }).click();
		}
		await expect(page).toHaveURL(/\/$/);
		expect(attempts).toEqual(
			requiredCode ? [undefined, "wrong", requiredCode] : [undefined],
		);
		await expectPrivate(page);
	});
}
