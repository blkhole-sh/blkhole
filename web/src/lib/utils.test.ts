import { expect, it } from "bun:test";
import { isAllDay } from "./utils";

it("recognizes equal start and end times as all-day, not only midnight", () => {
	expect(isAllDay("08:00", "08:00")).toBe(true);
	expect(isAllDay("00:00", "00:00")).toBe(true);
	expect(isAllDay("08:00", "08:05")).toBe(false);
});
