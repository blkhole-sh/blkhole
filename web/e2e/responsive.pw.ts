import { isAbsolute, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { expect, type Locator, type Page, test } from "@playwright/test";
import type {
	Device,
	List,
	QueryStats,
	Schedule,
	User,
} from "../src/lib/model";

const deviceName =
	"studio-recording-workstation-14-secondary-network-interface";
const listName = "Privacy and telemetry filters for the post-production studio";
const scheduleName = "Weekday focus sessions for the post-production studio";
const domain =
	"metrics.europe-west.observability.post-production-studio.example.test";
const quote =
	"Keep an open mind, but not so open that everything gets through.";
const dns = "9.9.9.9:53";

const devices: Device[] = [
	deviceName,
	"Editing suite iPad",
	"Travel laptop",
].map((name, i) => ({
	id: i + 1,
	userId: 1,
	name,
	os: ["macOS", "iOS", "Linux"][i] ?? "Linux",
	hash: `d42ac90${i}`,
	setupHostname: `d42ac90${i}.resolver.example.test`,
	scheduleNames: [scheduleName],
	scheduleIds: [1],
}));
const lists: List[] = [
	"Base protection",
	listName,
	"Advertising",
	"Marketing",
	"Telemetry",
	"Social widgets",
	"Malware",
	"Phishing",
	"Tracking pixels",
	"Experiments",
	"Beacons",
	"Affiliate redirects",
].map((name, i) => ({
	id: i + 1,
	userId: 1,
	name,
	isDefault: i === 0,
	rules: 12345 + i,
	schedules: i < 2 ? 1 : 0,
	description: `Domains associated with ${name.toLowerCase()} across studio devices and remote workstations.`,
	source: `https://filters.example.test/${i + 1}.txt`,
}));
const schedules: Schedule[] = [
	{
		id: 1,
		userId: 1,
		name: scheduleName,
		startTime: "09:00",
		endTime: "18:00",
		active: true,
		isDefault: false,
		monday: true,
		tuesday: true,
		wednesday: true,
		thursday: true,
		friday: true,
		saturday: false,
		sunday: false,
		deviceIds: devices.map((d) => d.id),
		deviceNames: devices.map((d) => d.name),
		listIds: [1, 2],
		listNames: ["Base protection", listName],
		ruleIds: [],
		rules: 24691,
	},
];
const user: User = {
	id: 1,
	name: "Studio admin",
	email: "admin@studio.example.test",
	isAdmin: true,
	timezone: "UTC",
	twoFactorEnabled: false,
	devices: devices.length,
	lists: lists.length,
	schedules: schedules.length,
};

async function mockApi(page: Page) {
	const now = Date.now();
	const stamp = (minutesAgo: number) =>
		new Date(now - minutesAgo * 60_000).toISOString();
	const samples = (counts: number[]) =>
		counts.map((count, i) => ({
			count,
			timestamp: stamp((counts.length - i) * 5),
		}));
	const reporting = devices.map((d, i) => ({
		...d,
		lastQueryAt: stamp(i === 1 ? 180 : 5),
	}));
	const stats: QueryStats = {
		total: samples([12340, 17050, 4200, 3070]),
		blocked: samples([2480, 2232, 511, 608]),
		qps: samples([12, 18, 5, 4]),
		blockedQps: samples([3, 4, 1, 2]),
		domains: [{ domain, count: 5170, blocked: 5120 }],
		activity: reporting.map((d) => ({
			deviceId: d.id,
			deviceName: d.name,
			lastQueryAt: d.lastQueryAt,
			hours: Array.from({ length: 24 }, (_, hour) => (hour * d.id) % 7),
		})),
	};
	const logs = devices.flatMap((d, i) =>
		Array.from({ length: 4 }, (_, n) => ({
			id: 12 - i * 4 - n,
			deviceId: d.id,
			deviceName: d.name,
			domain: `edge-${i}-${n}.${domain}`,
			blocked: n % 2 === 0,
			timestamp: Math.floor(now / 1000) - i * 240 - n * 60,
		})),
	);
	// Never intercept navigations, bundles, stylesheets or fonts: layout must come from the built app.
	await page.route("**/api/**", async (route) => {
		const { pathname, searchParams } = new URL(route.request().url());
		const deviceId = Number(searchParams.get("deviceId"));
		switch (`${route.request().method()} ${pathname}`) {
			case "POST /api/auth/refresh":
				return route.fulfill({ json: { user } });
			case "POST /api/auth/logout":
				return route.fulfill({ status: 204 });
			case "GET /api/quote":
				return route.fulfill({ json: { quote, author: "Studio handbook" } });
			case "GET /api/settings":
				return route.fulfill({ json: { upstreamDns: dns } });
			case "GET /api/users/1/devices":
				return route.fulfill({ json: reporting });
			case "GET /api/users/1/lists":
				return route.fulfill({ json: lists });
			case "GET /api/users/1/schedules":
				return route.fulfill({ json: schedules });
			case "GET /api/users/1/stats/queries":
				return route.fulfill({ json: stats });
			case "GET /api/users/1/logs": {
				const rows = logs.filter(
					(row) => !deviceId || row.deviceId === deviceId,
				);
				const offset = Number(searchParams.get("offset"));
				return route.fulfill({
					json: {
						items: rows.slice(
							offset,
							offset + Number(searchParams.get("limit") ?? 8),
						),
						total: rows.length,
					},
				});
			}
			default:
				throw new Error(
					`Missing responsive fixture: ${route.request().method()} ${pathname}`,
				);
		}
	});
}

const button = (scope: Page | Locator, name: string) =>
	scope.getByRole("button", { name, exact: true });
const text = (scope: Page | Locator, value: string) =>
	scope.getByText(value, { exact: true }).filter({ visible: true });
const rect = (target: Locator) =>
	target.evaluate((el) => el.getBoundingClientRect().toJSON() as DOMRect);

// Browser automation can scroll overflow:hidden ancestors and pan horizontally to click
// clipped controls. Scroll only vertically, in containers a user can actually scroll.
async function reachable(target: Locator) {
	await expect(target).toBeVisible();
	await target.evaluate((el) => {
		for (let p = el.parentElement; p; p = p.parentElement) {
			const root = p === document.scrollingElement;
			const overflow = getComputedStyle(p).overflowY;
			if (
				!(root && overflow === "visible") &&
				!["auto", "scroll", "overlay"].includes(overflow)
			)
				continue;
			if (p.scrollHeight <= p.clientHeight) continue;
			const r = el.getBoundingClientRect();
			const center = root
				? innerHeight / 2
				: p.getBoundingClientRect().top + p.clientHeight / 2;
			p.scrollTop += r.top + r.height / 2 - center;
		}
	});
	await expect(target).toBeInViewport({ ratio: 0.98 });
	await expect
		.poll(
			() =>
				target.evaluate((el) => {
					const r = el.getBoundingClientRect();
					return (
						r.left >= -1 &&
						r.right <= document.documentElement.clientWidth + 1 &&
						el.contains(
							document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2),
						)
					);
				}),
			{ message: `${target} should fit horizontally and not be covered` },
		)
		.toBe(true);
}

async function pageFits(page: Page) {
	const width = page.viewportSize()?.width;
	expect(
		await page.evaluate(() =>
			Math.max(document.body.scrollWidth, document.documentElement.scrollWidth),
		),
	).toBeLessThanOrEqual((width ?? 0) + 1);
}

async function dialogFits(dialog: Locator, page: Page) {
	await expect(dialog).toBeVisible();
	const box = await rect(dialog);
	const viewport = page.viewportSize();
	expect(box.left).toBeGreaterThan(0);
	expect(box.right).toBeLessThan(viewport?.width ?? 0);
	expect(box.top).toBeGreaterThanOrEqual(0);
	expect(box.bottom).toBeLessThanOrEqual((viewport?.height ?? 0) + 1);
}

const screenshotDir = process.env.RESPONSIVE_SCREENSHOTS;
async function screenshot(page: Page, state: string) {
	if (!screenshotDir) return;
	const repo = fileURLToPath(new URL("../../", import.meta.url));
	if (
		!isAbsolute(screenshotDir) ||
		!relative(repo, resolve(screenshotDir)).startsWith("..")
	)
		throw new Error(
			"RESPONSIVE_SCREENSHOTS must be an absolute directory outside the repository",
		);
	await page.screenshot({
		path: join(screenshotDir, `${page.viewportSize()?.width}-${state}.png`),
		animations: "disabled",
	});
}

for (const [width, height] of [
	[375, 667],
	[768, 1024],
	[1280, 800],
] as const) {
	test.describe(`${width}px`, () => {
		test.use({
			viewport: { width, height },
			isMobile: width < 768,
			hasTouch: width < 1024,
		});
		test.beforeEach(async ({ page }) => mockApi(page));

		test("public forms, sign-up link and blocked page", async ({ page }) => {
			await page.goto("/auth/signin");
			for (const [submit, footer, state] of [
				["SIGN IN", "Create an account", "signin"],
				["SIGN UP", "Already have an account? Sign in", "signup"],
			] as const) {
				const email = page.getByLabel("EMAIL", { exact: true });
				await reachable(email);
				const form = await rect(email);
				expect(form.left).toBeGreaterThan(0);
				expect(form.right).toBeLessThan(width);
				await reachable(page.getByLabel("PASSWORD", { exact: true }));
				await reachable(button(page, "Show password"));
				await reachable(button(page, submit));
				await pageFits(page);
				await screenshot(page, state);
				const link = page.getByRole("link", { name: footer });
				await reachable(link);
				await link.click();
			}
			await expect(page).toHaveURL(/\/auth\/signin$/);
			await page.goto("/blocked");
			await reachable(page.getByText(quote));
			await reachable(page.getByRole("link"));
			await pageFits(page);
			await screenshot(page, "blocked");
		});

		test("populated dashboard panels, long device filter and query pagination", async ({
			page,
		}) => {
			await page.goto("/");
			const device = page.getByRole("combobox", { name: "Device" });
			const range = page.getByRole("combobox", { name: "Range" });
			const active = page.getByRole("heading", { name: "ACTIVE SCHEDULES" });
			const log = page.getByRole("heading", { name: "LIVE QUERIES" });
			await expect(text(page, "36,660")).toBeVisible();
			await expect(text(page, "TOTAL")).toBeVisible(); // Non-empty chart, not just its header.
			const side = await rect(active),
				main = await rect(log);
			if (width < 1024) expect(side.top).toBeGreaterThan(main.bottom);
			else expect(side.left).toBeGreaterThanOrEqual(main.right);
			await reachable(device);
			await reachable(range);
			await pageFits(page);
			await screenshot(page, "dashboard");
			await reachable(text(page, domain));
			await reachable(text(page, `edge-0-0.${domain}`));
			await reachable(button(page, "EXPORT"));
			await screenshot(page, "live-queries");
			await reachable(button(page, "NEXT"));
			await button(page, "NEXT").click();
			await expect(text(page, "9–12 of 12")).toBeVisible();
			await reachable(
				page.getByRole("button", { name: /Editing suite iPad No queries/ }),
			);
			const activity = page.getByRole("button", {
				name: new RegExp(`^${deviceName}`),
			});
			await reachable(activity);
			await activity.click();
			await expect(device).toHaveValue("1");
			await reachable(device);
			await reachable(range);
			await pageFits(page);
			const list = page.getByRole("button", { name: new RegExp(listName) });
			await reachable(list);
			await list.click();
			await expect(page).toHaveURL(/\/lists#list-2$/);
		});

		for (const [path, heading, cta, id, label] of [
			["/devices", "Devices", "ADD DEVICE", "device-1", deviceName],
			["/lists", "Blocklists", "CREATE BLOCKLIST", "list-2", listName],
			[
				"/schedules",
				"Schedules",
				"CREATE SCHEDULE",
				"schedule-1",
				scheduleName,
			],
		] as const) {
			test(`${heading}: populated tiles and actions`, async ({ page }) => {
				await page.goto(path);
				await reachable(
					page.getByRole("heading", { name: heading, exact: true }),
				);
				await reachable(button(page, cta));
				const tile = page.locator(`#${id}`),
					name = text(tile, label),
					edit = button(tile, "EDIT");
				await expect(name).toBeVisible();
				await pageFits(page);
				await screenshot(page, path.slice(1));
				if (width === 375)
					expect((await rect(edit)).top).toBeGreaterThanOrEqual(
						(await rect(name)).bottom - 1,
					);
				await reachable(name);
				await reachable(edit);
				await reachable(button(tile, "DELETE"));
				if (path === "/lists") {
					await reachable(text(tile, "12,346 rules"));
					await reachable(
						button(page.locator(`#list-${lists.length}`), "EDIT"),
					);
				} else {
					const tag = text(tile, path === "/devices" ? scheduleName : listName);
					await reachable(
						path === "/devices"
							? button(tile, "SETUP")
							: tile.getByRole("switch"),
					);
					await reachable(tag);
					await tag.click();
					await expect(page).toHaveURL(
						path === "/devices" ? /\/schedules#schedule-1$/ : /\/lists#list-2$/,
					);
				}
			});
		}

		test("settings account and admin DNS controls", async ({ page }) => {
			await page.goto("/settings");
			const email = page.getByLabel("EMAIL", { exact: true }),
				server = page.getByLabel("UPSTREAM DNS SERVER");
			await expect(email).toHaveValue(user.email);
			await expect(server).toHaveValue(dns);
			await pageFits(page);
			await screenshot(page, "settings");
			for (const control of [
				button(page, "SAVE"),
				email,
				button(page, "CHANGE PASSWORD"),
				button(page, "DELETE ACCOUNT"),
				server,
			])
				await reachable(control);
		});

		test("single-step device dialog and tall multi-step schedule dialog", async ({
			page,
		}) => {
			await page.goto("/devices");
			const add = button(page, "ADD DEVICE"),
				dialog = page.getByRole("dialog");
			await add.click();
			await dialogFits(dialog, page);
			await reachable(dialog.getByLabel("DEVICE NAME"));
			await reachable(button(dialog, "Windows"));
			await reachable(button(dialog, "CONFIRM"));
			await screenshot(page, "device-dialog");
			await page.keyboard.press("Escape");
			await expect(dialog).toBeHidden();
			await expect(add).toBeFocused();

			await page.goto("/schedules");
			const create = button(page, "CREATE SCHEDULE");
			await create.click();
			await dialogFits(dialog, page);
			await dialog.getByLabel("SCHEDULE NAME").fill("Recording session");
			await reachable(dialog.getByLabel("TIME END"));
			await reachable(button(dialog, "NEXT"));
			await button(dialog, "NEXT").click();
			const choices = dialog.getByRole("checkbox");
			await expect(choices).toHaveCount(lists.length);
			await dialogFits(dialog, page);
			await screenshot(page, "schedule-blocklists");
			await reachable(choices.last());
			await choices.last().check();
			await reachable(button(dialog, "NEXT"));
			await button(dialog, "NEXT").click();
			const workstation = dialog.getByRole("checkbox", { name: deviceName });
			await reachable(workstation);
			await workstation.check();
			await reachable(button(dialog, "CONFIRM"));
			await dialogFits(dialog, page);
			await screenshot(page, "schedule-devices");
			await button(dialog, "BACK").click();
			await expect(choices.last()).toBeChecked();
			await page.keyboard.press("Escape");
			await expect(dialog).toBeHidden();
			await expect(create).toBeFocused();
		});

		test("navigation remains usable with keyboard, pointer and route changes", async ({
			page,
		}) => {
			await page.goto("/devices");
			const open = button(page, "Open navigation"),
				menu = page.getByRole("dialog", { name: "Navigation menu" });
			const nav = page.getByRole("navigation");
			const mobile = width < 768;
			await expect(
				page.getByRole("heading", { name: "Devices", exact: true }),
			).toBeVisible();
			if (mobile) {
				await expect(nav).toBeHidden();
				await reachable(open);
				await open.focus();
				await page.keyboard.press("Enter");
				await expect(menu).toBeVisible();
				const close = button(menu, "Close navigation");
				await expect(close).toBeFocused();
				await page.keyboard.press("Shift+Tab");
				await expect(button(menu, "SIGN OUT")).toBeFocused();
				await page.keyboard.press("Tab");
				await expect(close).toBeFocused();
				await screenshot(page, "navigation");
				await page.keyboard.press("Escape");
				await expect(menu).toBeHidden();
				await expect(open).toBeFocused();
				await open.click();
				await close.click();
				await expect(open).toBeFocused();
				await open.click();
				const drawer = await rect(menu);
				const backdropX =
					drawer.left > width - drawer.right
						? drawer.left / 2
						: (width + drawer.right) / 2;
				expect(backdropX < drawer.left || backdropX > drawer.right).toBe(true);
				await page.mouse.click(backdropX, height / 2);
				await expect(menu).toBeHidden();
				await expect(open).toBeFocused();
				await page.setViewportSize({ width: 767, height });
				await open.click();
				await expect(menu).toBeVisible();
				await page.setViewportSize({ width: 768, height });
				await expect(menu).toBeHidden();
				await expect(open).toBeHidden();
				await expect(nav).toBeVisible();
				await page.setViewportSize({ width, height });
			} else {
				await expect(open).toBeHidden();
				await expect(nav).toBeVisible();
				const link = nav.getByRole("link", { name: "DEVICES" });
				expect((await rect(link)).right).toBeLessThanOrEqual(
					(
						await rect(
							page.getByRole("heading", { name: "Devices", exact: true }),
						)
					).left,
				);
			}
			for (const [label, path] of [
				["BLOCKLISTS", "/lists"],
				["SCHEDULES", "/schedules"],
				["SETTINGS", "/settings"],
				["DASHBOARD", "/"],
				["DEVICES", "/devices"],
			] as const) {
				if (mobile) await open.click();
				const link = nav.getByRole("link", { name: label, exact: true });
				await reachable(link);
				await link.click();
				await expect(page).toHaveURL((url) => url.pathname === path);
				await expect(menu).toBeHidden();
				await expect(
					page.getByRole("heading", { name: new RegExp(`^${label}$`, "i") }),
				).toBeVisible();
			}
			if (mobile) await open.click();
			const logout = button(page, "SIGN OUT");
			await reachable(logout);
			await logout.click();
			await expect(page).toHaveURL(/\/auth\/signin$/);
		});
	});
}
