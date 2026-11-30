import { expect, test } from "@playwright/test";

test("a signed-out visitor can open /blocked directly", async ({
	page,
	baseURL,
}) => {
	const quoteURL = `${baseURL}/api/quote`;
	const apiRequests: string[] = [];
	await page.route("**/api/**", (route) => {
		const url = route.request().url();
		apiRequests.push(url);
		return url === quoteURL
			? route.fulfill({ json: { quote: "Public quote", author: "Test" } })
			: route.fulfill({ status: 401 });
	});
	await page.goto("/blocked");
	await expect(page.getByText("THIS PAGE HAS BEEN BLOCKED.")).toBeVisible();
	await expect(page.getByText('"Public quote"')).toBeVisible();
	await expect(page).toHaveURL(`${baseURL}/blocked`);
	expect(apiRequests).toEqual([quoteURL]);
});
