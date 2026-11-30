import { describe, expect, it } from "bun:test";
import { domain, scheduleTime, upstreamDNS, url } from "./validate";

describe("blocklist URL", () => {
	it("accepts an absolute HTTPS URL", () => {
		expect(url()(" https://example.com/ads.txt?version=1 ")).toBeUndefined();
		expect(url()("HTTPS://example.com/feeds/@ads")).toBeUndefined();
	});

	it.each([
		"/list.txt",
		"./list.txt",
		"../list.txt",
		"file:///list.txt",
		"http://example.com/ads.txt",
		"https://",
		"https://host:99999/ads.txt",
		"https://user:password@example.com/ads.txt",
		"https://@example.com/ads.txt",
		"https:///example.com/ads.txt",
		"https://broken host/ads.txt",
		"https://example.com\nentry.test",
	])("rejects %s", (source) => {
		expect(url()(source)).toBeTruthy();
	});
});

describe("upstreamDNS", () => {
	for (const value of [
		"1.1.1.1:53",
		"127.0.0.1:1",
		"[2001:db8::1]:65535",
		"[::ffff:192.0.2.1]:53",
	]) {
		it(`accepts ${value}`, () => expect(upstreamDNS(value)).toBeUndefined());
	}
	for (const value of [
		"example.com:53",
		"999.999.999.999:99999",
		"1.2.3:53",
		"01.2.3.4:53",
		"[1.1.1.1]:53",
		"0.0.0.0:53",
		"[::]:53",
		"[0:0:0:0:0:0:0:0]:53",
		"[::ffff:0.0.0.0]:53",
		"1.1.1.1:0",
		"1.1.1.1:65536",
		"1.1.1.1:domain",
		"1.1.1.1:",
		"1.1.1.1",
		"[1:2:3]:53",
		"::1:53",
		"[fe80::1%eth0]:53",
	]) {
		it(`rejects ${value}`, () => expect(upstreamDNS(value)).toBeDefined());
	}
});

describe("domain", () => {
	it("accepts DNS hostnames", () => {
		expect(domain()("example.com")).toBeUndefined();
		expect(domain()("ads.eu.example.com")).toBeUndefined();
		expect(domain()("xn--bcher-kva.example")).toBeUndefined();
	});

	it("rejects URLs and malformed hostnames", () => {
		expect(domain()("https://example.com")).toBe("Invalid domain");
		expect(domain()("example")).toBe("Invalid domain");
		expect(domain()("-ads.example.com")).toBe("Invalid domain");
		expect(domain()("ads..example.com")).toBe("Invalid domain");
	});
});

it("accepts only HH:MM times on five-minute boundaries", () => {
	for (const t of ["00:00", "08:05", "23:55"])
		expect(scheduleTime(t)).toBeUndefined();
	for (const t of ["", "08:01", "08:60", "24:00", "12:05:01"])
		expect(scheduleTime(t)).toBeDefined();
});
