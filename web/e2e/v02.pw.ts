import { expect, type Page, test } from "@playwright/test";

const TEST_CHALLENGE = "dGVzdC1jaGFsbGVuZ2UtMTIzNDU2";
const TEST_USER_HANDLE = "dGVzdC11c2VyLWhhbmRsZS0xMjM0";

async function enableVirtualPasskey(page: Page) {
	const cdp = await page.context().newCDPSession(page);
	await cdp.send("WebAuthn.enable");
	await cdp.send("WebAuthn.addVirtualAuthenticator", {
		options: {
			protocol: "ctap2",
			transport: "internal",
			hasResidentKey: true,
			hasUserVerification: true,
			isUserVerified: true,
			automaticPresenceSimulation: true,
		},
	});
	return cdp;
}

test("open invite 3-step registration wizard with virtual passkey", async ({
	page,
}) => {
	await enableVirtualPasskey(page);

	let finishedPayload: Record<string, unknown> | undefined;

	await page.route("**/api/invites/open123", (route) =>
		route.fulfill({ json: { mode: "open", domain: "blkhole.sh" } }),
	);
	await page.route("**/api/invites/open123/begin", (route) =>
		route.fulfill({
			json: {
				challenge_id: "ch-open-1",
				publicKey: {
					challenge: TEST_CHALLENGE,
					rp: { id: "localhost", name: "blkhole" },
					user: { id: TEST_USER_HANDLE, name: "ari", displayName: "ari" },
					pubKeyCredParams: [{ type: "public-key", alg: -7 }],
					authenticatorSelection: {
						residentKey: "preferred",
						userVerification: "preferred",
					},
				},
			},
		}),
	);
	await page.route("**/api/invites/open123/finish", (route) => {
		finishedPayload = route.request().postDataJSON();
		return route.fulfill({
			json: {
				username: "ari",
				mcp_url: "https://blkhole.sh/mcp",
				mcp_token: "blk_first_token",
			},
		});
	});

	await page.goto("/i/open123");
	await expect(page.getByText("INVITATION")).toBeVisible();
	await expect(
		page.getByRole("heading", { name: "Hello, human." }),
	).toBeVisible();

	await page.getByLabel("USERNAME").fill("ari");
	await expect(page.getByText("blkhole.sh/ari")).toBeVisible();
	await page.getByRole("button", { name: "CONTINUE WITH PASSKEY" }).click();

	// Step 2: MCP Setup with pre-filled token and client tabs.
	await expect(page.getByText("MCP SETUP")).toBeVisible();
	await expect(
		page.getByRole("heading", { name: "Connect your agent." }),
	).toBeVisible();
	await expect(page.locator("code")).toContainText("blk_first_token");
	await page.getByRole("tab", { name: "Cursor" }).click();
	await expect(page.locator("code")).toContainText("mcpServers");
	expect(finishedPayload?.challenge_id).toBe("ch-open-1");

	// Step 3: Handoff.
	await page.getByRole("button", { name: "DONE" }).click();
	await expect(page.getByText("ALL SET")).toBeVisible();
	await expect(
		page.getByRole("heading", { name: "Run /onboarding in your agent." }),
	).toBeVisible();
});

test("expired and recovery invite states", async ({ page }) => {
	await page.route("**/api/invites/expired1", (route) =>
		route.fulfill({ status: 404, json: { error: "invite expired" } }),
	);
	await page.goto("/i/expired1");
	await expect(page.getByText("EXPIRED")).toBeVisible();
	await expect(
		page.getByRole("heading", { name: "Invite no longer valid." }),
	).toBeVisible();

	await page.route("**/api/invites/rec1", (route) =>
		route.fulfill({
			json: { mode: "recovery", username: "ari", domain: "blkhole.sh" },
		}),
	);
	await page.goto("/i/rec1");
	await expect(page.getByText("RECOVERY")).toBeVisible();
	await expect(
		page.getByRole("heading", { name: "Welcome back, ari." }),
	).toBeVisible();
	await expect(
		page.getByRole("button", { name: "SET NEW PASSKEY" }),
	).toBeVisible();
});

test("passkey login and setup page actions", async ({ page }) => {
	await enableVirtualPasskey(page);

	let signedIn = false;
	let credId = "";

	// Register a credential in the virtual authenticator via a quick invite step first
	// so subsequent assertion ceremonies have a matching credential in Chromium.
	await page.route("**/api/invites/seed1", (route) =>
		route.fulfill({ json: { mode: "named", username: "ari" } }),
	);
	await page.route("**/api/invites/seed1/begin", (route) =>
		route.fulfill({
			json: {
				challenge_id: "ch-seed",
				publicKey: {
					challenge: TEST_CHALLENGE,
					rp: { id: "localhost", name: "blkhole" },
					user: { id: TEST_USER_HANDLE, name: "ari", displayName: "ari" },
					pubKeyCredParams: [{ type: "public-key", alg: -7 }],
				},
			},
		}),
	);
	await page.route("**/api/invites/seed1/finish", (route) => {
		const body = route.request().postDataJSON();
		credId = body.credential.id;
		return route.fulfill({
			json: {
				username: "ari",
				mcp_url: "https://blkhole.sh/mcp",
				mcp_token: "blk_seed",
			},
		});
	});

	await page.goto("/i/seed1");
	await page.getByRole("button", { name: "CONFIRM WITH PASSKEY" }).click();
	await expect(page.getByText("MCP SETUP")).toBeVisible();

	// Now exercise /<username> login (unknown user -> 404, valid user -> Passkey -> / setup).
	await page.route("**/api/login/ghost", (route) =>
		route.fulfill({ status: 404, json: { error: "user not found" } }),
	);
	await page.route("**/api/me", (route) => {
		if (!signedIn) {
			return route.fulfill({ status: 401, json: { error: "unauthorized" } });
		}
		return route.fulfill({
			json: {
				username: "ari",
				mcp_url: "https://blkhole.sh/mcp",
				passkeys: [{ id: credId, name: "MacBook" }],
				devices: [{ name: "iphone", os: "ios" }],
				logging: true,
			},
		});
	});

	await page.goto("/ghost");
	await expect(
		page.getByRole("heading", { name: "Nothing here." }),
	).toBeVisible();

	await page.route("**/api/login/ari", (route) =>
		route.fulfill({ json: { username: "ari" } }),
	);
	await page.route("**/api/login/ari/begin", (route) =>
		route.fulfill({
			json: {
				challenge_id: "ch-login-1",
				publicKey: {
					challenge: TEST_CHALLENGE,
					rpId: "localhost",
					allowCredentials: [{ type: "public-key", id: credId }],
				},
			},
		}),
	);
	await page.route("**/api/login/ari/finish", (route) => {
		signedIn = true;
		return route.fulfill({ json: { username: "ari" } });
	});

	await page.goto("/ari");
	await expect(
		page.getByRole("heading", { name: "Hello, ari." }),
	).toBeVisible();
	await page.getByRole("button", { name: "CONTINUE WITH PASSKEY" }).click();

	// Redirected to / Setup view.
	await expect(page).toHaveURL(/\/$/);
	await expect(
		page.getByText(
			"Manage devices, lists, schedules, and logs via your agent.",
		),
	).toBeVisible();

	// Last passkey REMOVE button must be disabled.
	const passkeysSection = page.locator(
		'section[aria-labelledby="section-passkeys"]',
	);
	await expect(
		passkeysSection.getByRole("button", { name: "REMOVE" }),
	).toBeDisabled();

	// Regenerate MCP token reveals the new token once.
	await page.route("**/api/mcp/regenerate", (route) =>
		route.fulfill({
			json: { mcp_url: "https://blkhole.sh/mcp", mcp_token: "blk_rotated_999" },
		}),
	);
	await page.getByRole("button", { name: "REGENERATE TOKEN" }).click();
	await page.getByRole("button", { name: "CONFIRM REGENERATE" }).click();
	await expect(page.locator("code")).toContainText("blk_rotated_999");

	// Remove device with confirmation.
	await page.route("**/api/devices/iphone", (route) =>
		route.fulfill({ json: { deleted: true } }),
	);
	const devicesSection = page.locator(
		'section[aria-labelledby="section-devices"]',
	);
	await devicesSection.getByRole("button", { name: "REMOVE" }).click();
	await devicesSection.getByRole("button", { name: "CONFIRM REMOVE" }).click();
	await expect(
		devicesSection.getByText("No devices configured."),
	).toBeVisible();

	// Toggle logging and delete logs.
	await page.route("**/api/logging", (route) =>
		route.fulfill({ json: { logging: false } }),
	);
	await page.route("**/api/logs", (route) =>
		route.fulfill({ json: { deleted: true } }),
	);
	await page.getByLabel("Query logging").uncheck();
	await expect(page.getByLabel("Query logging")).not.toBeChecked();
	await page.getByRole("button", { name: "DELETE LOGS" }).click();
	await page.getByRole("button", { name: "CONFIRM DELETE LOGS" }).click();

	// Delete account requires Passkey re-verification and returns to logged-out landing.
	await page.route("**/api/account/delete/begin", (route) =>
		route.fulfill({
			json: {
				challenge_id: "ch-del-1",
				publicKey: {
					challenge: TEST_CHALLENGE,
					rpId: "localhost",
					allowCredentials: [{ type: "public-key", id: credId }],
				},
			},
		}),
	);
	await page.route("**/api/account/delete/finish", (route) => {
		signedIn = false;
		return route.fulfill({ json: { deleted: true } });
	});
	await page.getByRole("button", { name: "DELETE ACCOUNT" }).click();
	await expect(
		page.getByText("Permanent. Your devices lose DNS immediately."),
	).toBeVisible();
	await page.getByRole("button", { name: "CONFIRM WITH PASSKEY" }).click();
	await expect(page.getByRole("heading", { name: "blkhole" })).toBeVisible();
});

test("renders blocked page with quote", async ({ page }) => {
	await page.route("**/api/quote", (route) =>
		route.fulfill({ json: { quote: "Less is more.", author: "Mies" } }),
	);
	await page.goto("/blocked");
	await expect(page.getByText("THIS PAGE HAS BEEN BLOCKED.")).toBeVisible();
	await expect(page.getByText('"Less is more."')).toBeVisible();
});
