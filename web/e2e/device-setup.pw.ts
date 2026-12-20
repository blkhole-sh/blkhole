import { expect, test } from "@playwright/test";

const domain = "encrypted-resolver.self-hosted-infrastructure.example.test";
const platforms = ["Windows", "Linux", "Android", "iOS", "macOS"] as const;
const devices = platforms.map((os, index) => {
	const hash = `d72eae8${index}`;
	return {
		id: index + 1,
		os,
		hash,
		name: `${os} device`,
		userId: 1,
		setupHostname: `${hash}.${domain}`,
		scheduleIds: [],
		scheduleNames: [],
	};
});
test.use({ viewport: { width: 375, height: 667 } });

for (const device of devices) {
	test(`${device.os} setup uses the configured resolver and fits on mobile`, async ({
		page,
	}) => {
		await page.route("**/api/**", (route) => {
			const path = new URL(route.request().url()).pathname;
			if (path === "/api/auth/refresh")
				return route.fulfill({
					json: {
						user: { id: 1, email: "admin@example.test", timezone: "UTC" },
					},
				});
			if (path === "/api/users/1/devices")
				return route.fulfill({ json: devices });
			if (path === "/api/ca.cer" && route.request().method() === "HEAD")
				return route.fulfill({ status: 200 });
			if (path === `/api/devices/${device.id}/config`)
				return route.fulfill({
					contentType: "application/x-apple-aspen-config",
					body: "profile",
				});
			return route.abort();
		});
		await page.goto("/devices");
		await page
			.locator(`#device-${device.id}`)
			.getByRole("button", { name: "SETUP" })
			.click();
		const dialog = page.getByRole("dialog"),
			host = device.setupHostname;
		await expect(dialog).toContainText(host);
		await expect(dialog).not.toContainText(
			/blkhole\.sh|localhost|127\.0\.0\.1/,
		);
		switch (device.os) {
			case "Windows":
				await expect(dialog).toContainText(
					`Resolve-DnsName -Name '${host}' -Type A -DnsOnly`,
				);
				await expect(dialog).toContainText(
					"numeric IPAddress from an A record",
				);
				await expect(dialog).toContainText(
					"numeric address into Preferred DNS",
				);
				await expect(dialog).toContainText("IPv6");
				await expect(dialog).toContainText("-Type AAAA");
				await expect(dialog).toContainText("On (manual template)");
				await expect(dialog).toContainText(`https://${host}/dns-query`);
				await expect(dialog).toContainText(
					/Fallback to plaintext to Off.*Save/,
				);
				await expect(dialog).not.toContainText(
					/automatic template|\b(?:\d{1,3}\.){3}\d{1,3}\b/i,
				);
				await expect(
					dialog.getByRole("link", { name: "DOWNLOAD ROOT CA CERTIFICATE" }),
				).toHaveAttribute("href", "/api/ca.cer");
				await expect(dialog).toContainText(
					"Trusted Root Certification Authorities",
				);
				await expect(dialog).toContainText("security.enterprise_roots.enabled");
				break;
			case "Linux":
				await expect(dialog).toContainText(`host='${host}'`);
				await expect(dialog).toContainText('getent ahosts "$host"');
				await expect(dialog).toContainText('"DNS=" $1 "#" host');
				await expect(dialog).not.toContainText(`DNS=${host}`);
				await expect(dialog).toContainText("DNSOverTLS=yes");
				await expect(dialog).toContainText(
					"sudo systemctl restart systemd-resolved",
				);
				await expect(
					dialog.getByRole("link", { name: "DOWNLOAD ROOT CA CERTIFICATE" }),
				).toHaveAttribute("href", "/api/ca.cer");
				await expect(dialog).toContainText("update-ca-certificates");
				await expect(dialog).toContainText("Firefox");
				await expect(dialog).not.toContainText(
					"security.enterprise_roots.enabled",
				);
				break;
			case "Android":
				await expect(dialog).toContainText("Private DNS provider hostname");
				await expect(dialog.getByText(host, { exact: true })).toBeVisible();
				await expect(
					dialog.getByRole("link", { name: "DOWNLOAD ROOT CA CERTIFICATE" }),
				).toHaveAttribute("href", "/api/ca.cer");
				await expect(dialog).toContainText("CA certificate");
				await expect(dialog).toContainText("Use third party CA certificates");
				break;
			default: {
				const download = page.waitForEvent("download");
				await dialog
					.getByRole("button", { name: "CONFIGURATION PROFILE" })
					.click();
				expect((await download).suggestedFilename()).toBe(
					"blkhole.mobileconfig",
				);
				if (device.os === "iOS") {
					await expect(dialog).toContainText("Certificate Trust Settings");
					await expect(dialog).toContainText("blkhole Root CA");
					await expect(dialog).toContainText("force-close and reopen");
				} else {
					await expect(dialog).toContainText("Keychain Access");
					await expect(dialog).toContainText("Secure Sockets Layer (SSL)");
					await expect(dialog).toContainText("Always Trust");
					await expect(dialog).toContainText(
						"security.enterprise_roots.enabled",
					);
					await expect(
						dialog.getByRole("link", { name: "blkhole-root-ca.cer" }),
					).toHaveAttribute("href", "/api/ca.cer");
				}
			}
		}
		const overflowing = await dialog.evaluate((el) =>
			[...el.querySelectorAll<HTMLElement>("form,ol,li,pre,code")]
				.filter(
					(node) =>
						node.clientWidth > 0 && node.scrollWidth > node.clientWidth + 1,
				)
				.map((node) => node.tagName),
		);
		expect(overflowing).toEqual([]);
		const lastStep = dialog.getByRole("listitem").last();
		await lastStep.scrollIntoViewIfNeeded();
		await expect(lastStep).toBeInViewport();
		await expect(dialog.getByRole("button", { name: "DONE" })).toBeInViewport();
	});
}

test("setup omits Root CA steps when the server has no active Root CA", async ({
	page,
}) => {
	const iosDevice = devices.find((d) => d.os === "iOS");
	if (!iosDevice) throw new Error("missing iOS test device");

	await page.route("**/api/**", (route) => {
		const path = new URL(route.request().url()).pathname;
		if (path === "/api/auth/refresh")
			return route.fulfill({
				json: {
					user: { id: 1, email: "admin@example.test", timezone: "UTC" },
				},
			});
		if (path === "/api/users/1/devices")
			return route.fulfill({ json: devices });
		if (path === "/api/ca.cer") return route.fulfill({ status: 503 });
		return route.abort();
	});

	await page.goto("/devices");

	// iOS shows DNS-only profile instructions without Certificate Trust Settings.
	await page
		.locator(`#device-${iosDevice.id}`)
		.getByRole("button", { name: "SETUP" })
		.click();
	const dialog = page.getByRole("dialog");
	await expect(dialog).toContainText(iosDevice.setupHostname);
	await expect(dialog).not.toContainText("blkhole Root CA");
	await expect(dialog).not.toContainText("Certificate Trust Settings");
	await dialog.getByRole("button", { name: "DONE" }).click();

	// Linux shows systemd-resolved instructions without Root CA download.
	await page
		.locator("#device-2")
		.getByRole("button", { name: "SETUP" })
		.click();
	await expect(dialog).toContainText("systemd-resolved");
	await expect(
		dialog.getByRole("link", { name: "DOWNLOAD ROOT CA CERTIFICATE" }),
	).toHaveCount(0);
});
