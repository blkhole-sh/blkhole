import { expect, test } from "@playwright/test";

for (const [id, isAdmin] of [
	[1, true],
	[2, false],
] as const) {
	test(`account ${id} can save email and timezone${isAdmin ? " and instance DNS" : " without accessing DNS"}`, async ({
		page,
	}) => {
		const user = {
			id,
			email: "old@example.test",
			timezone: "US/Eastern",
			isAdmin,
			name: "Test",
			lists: 0,
			schedules: 0,
			devices: 0,
		};
		const calls: string[] = [];
		const edits: unknown[] = [];
		if (!isAdmin) {
			await page.addInitScript(() =>
				Reflect.deleteProperty(Intl, "supportedValuesOf"),
			);
		}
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
				const patch = req.postDataJSON();
				edits.push(patch);
				Object.assign(user, patch);
				return route.fulfill({ status: isAdmin ? 200 : 202, json: user });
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
		const zone = page.getByRole("combobox", { name: "TIMEZONE" });
		await expect(zone).toHaveValue("US/Eastern");
		await zone.fill("Asia/Kathmandu");
		await page.getByLabel("EMAIL", { exact: true }).fill("new@example.test");
		const save = page.getByRole("button", { name: "SAVE", exact: true });
		await save.click();
		await expect
			.poll(() => edits)
			.toEqual([{ email: "new@example.test", timezone: "Asia/Kathmandu" }]);
		await expect(save).toBeVisible();
		await zone.fill("UTC");
		await save.click();
		await expect.poll(() => edits.at(1)).toEqual({ timezone: "UTC" });
		await expect
			.poll(() =>
				page.evaluate(
					() => JSON.parse(localStorage.getItem("user") ?? "null")?.timezone,
				),
			)
			.toBe("UTC");
		if (!isAdmin)
			await expect(
				page.getByText("Your change was saved.", { exact: false }),
			).toBeVisible();
		expect(calls.filter((call) => call.endsWith("/api/settings"))).toEqual(
			isAdmin ? ["GET /api/settings", "PATCH /api/settings"] : [],
		);
		expect(upstreamDns).toBe(isAdmin ? "1.1.1.1:53" : "9.9.9.9:53");
	});
}
