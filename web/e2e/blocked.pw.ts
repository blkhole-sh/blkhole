import { expect, test } from "@playwright/test";

test("renders blocked page", async ({ page }) => {
	await page.route("**/api/quote", (route) =>
		route.fulfill({ json: { quote: "Less is more.", author: "Mies" } }),
	);
	await page.goto("/blocked");
	await expect(page.getByText("THIS PAGE HAS BEEN BLOCKED.")).toBeVisible();
});
