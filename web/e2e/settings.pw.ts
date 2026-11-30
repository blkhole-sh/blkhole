import { expect, test } from "@playwright/test";

for (const [id, isAdmin] of [
	[1, true],
	[2, false],
] as const) {
	test(`account ${id} can save its email${isAdmin ? " and instance DNS" : " without accessing DNS"}`, async ({
		page,
	}) => {
		const user = {
			id,
			email: "old@example.test",
			isAdmin,
			name: "Test",
			lists: 0,
			schedules: 0,
			devices: 0,
		};
		const calls: string[] = [];
		let email = user.email;
		let upstreamDns = "9.9.9.9:53";
		await page.addInitScript(
			(stale) => localStorage.setItem("user", JSON.stringify(stale)),
			{ ...user, isAdmin: !isAdmin },
		);
		await page.route("**/api/**", async (route) => {
			const req = route.request();
			const key = `${req.method()} ${new URL(req.url()).pathname}`;
			calls.push(key);
			if (key === "POST /api/auth/refresh")
				return route.fulfill({ json: { user } });
			if (key === `PATCH /api/users/${id}`) {
				email = req.postDataJSON().email;
				return route.fulfill({ json: { ...user, email } });
			}
			if (isAdmin && key === "GET /api/settings")
				return route.fulfill({ json: { upstreamDns } });
			if (isAdmin && key === "PATCH /api/settings") {
				upstreamDns = req.postDataJSON().upstreamDns;
				return route.fulfill({ json: { upstreamDns } });
			}
			return route.fulfill({ status: 403 });
		});
		await page.goto("/settings");
		await expect(page.getByLabel("EMAIL", { exact: true })).toHaveValue(
			user.email,
		);
		const dns = page.getByLabel("UPSTREAM DNS SERVER");
		if (isAdmin) {
			await expect(dns).toHaveValue(upstreamDns);
			await dns.fill("1.1.1.1:53");
		} else {
			await expect(dns).toHaveCount(0);
		}
		await page.getByLabel("EMAIL", { exact: true }).fill("new@example.test");
		await page.getByRole("button", { name: "SAVE", exact: true }).click();
		await expect.poll(() => email).toBe("new@example.test");
		await expect(
			page.getByRole("button", { name: "SAVE", exact: true }),
		).toBeVisible();
		expect(calls.filter((call) => call.endsWith("/api/settings"))).toEqual(
			isAdmin ? ["GET /api/settings", "PATCH /api/settings"] : [],
		);
		expect(upstreamDns).toBe(isAdmin ? "1.1.1.1:53" : "9.9.9.9:53");
	});
}
