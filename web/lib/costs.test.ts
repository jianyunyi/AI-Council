import { describe, expect, it } from "vitest";
import { capPercent, fmtTokens, fmtUSD, labelPurpose, windowFor } from "./costs";

describe("cost formatting", () => {
	it("formats tokens", () => {
		expect(fmtTokens(950)).toBe("950");
		expect(fmtTokens(12_345)).toBe("12.3K");
		expect(fmtTokens(2_500_000)).toBe("2.50M");
	});
	it("never shows unpriced as $0", () => {
		expect(fmtUSD(undefined)).toBe("未定价");
		expect(fmtUSD(0.0025)).toBe("$0.0025");
		expect(fmtUSD(3.5)).toBe("$3.50");
	});
	it("labels purposes and falls back to the raw key", () => {
		expect(labelPurpose("redteam")).toBe("红队");
		expect(labelPurpose("future_purpose")).toBe("future_purpose");
	});
	it("builds RFC3339 windows without milliseconds", () => {
		const w = windowFor(7, new Date("2026-11-25T10:00:00.123Z"));
		expect(w.to).toBe("2026-11-25T10:00:00Z");
		expect(w.from).toBe("2026-11-18T10:00:00Z");
	});
	it("computes cap usage only when a cap exists", () => {
		expect(capPercent(50, 0)).toBeNull();
		expect(capPercent(50, 200)).toBe(25);
		expect(capPercent(500, 200)).toBe(100);
	});
});
