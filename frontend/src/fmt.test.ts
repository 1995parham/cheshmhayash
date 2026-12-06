import { describe, expect, it } from "vitest";
import { bytes, duration, iso, num, shortId } from "./fmt";

describe("num", () => {
  it("formats numbers and shows a dash for missing values", () => {
    expect(num(null)).toBe("—");
    expect(num(undefined)).toBe("—");
    expect(num(0)).toBe((0).toLocaleString());
    expect(num(1234567)).toBe((1234567).toLocaleString());
  });
});

describe("bytes", () => {
  it("uses binary units with precision that shrinks as the value grows", () => {
    expect(bytes(null)).toBe("—");
    expect(bytes(0)).toBe("0 B");
    expect(bytes(1023)).toBe("1023 B");
    expect(bytes(1024)).toBe("1.00 KiB");
    expect(bytes(1536)).toBe("1.50 KiB");
    expect(bytes(50 * 1024)).toBe("50.0 KiB");
    expect(bytes(500 * 1024)).toBe("500 KiB");
    expect(bytes(5 * 1024 ** 3)).toBe("5.00 GiB");
    expect(bytes(2 * 1024 ** 5)).toBe("2.00 PiB");
  });

  it("falls back to EiB past the last unit", () => {
    expect(bytes(4 * 1024 ** 6)).toBe("4.0e+0 EiB");
  });
});

describe("duration", () => {
  it("formats nanoseconds at the largest two units", () => {
    expect(duration(undefined)).toBe("—");
    expect(duration(1.5e9)).toBe("1.5s");
    expect(duration(125e9)).toBe("2m 5s");
    expect(duration((3 * 3600 + 7 * 60) * 1e9)).toBe("3h 7m");
    expect(duration((2 * 86400 + 5 * 3600) * 1e9)).toBe("2d 5h");
  });
});

describe("iso", () => {
  it("shows a dash for empty input and a local date otherwise", () => {
    expect(iso(null)).toBe("—");
    expect(iso("")).toBe("—");
    const s = "2026-12-07T10:00:00Z";
    expect(iso(s)).toBe(new Date(s).toLocaleString());
  });
});

describe("shortId", () => {
  it("keeps short ids and elides the middle of long ones", () => {
    expect(shortId(null)).toBe("");
    expect(shortId("abc")).toBe("abc");
    expect(shortId("0123456789abcdef")).toBe("0123456789abcdef");
    expect(shortId("NDJWE4SOUJOJT2TXKZ6GV7XRLJAIFVHJ3ZUIDJHZQ7ZMYKAD4DJWOB5D")).toBe(
      "NDJWE4SO…JWOB5D",
    );
  });
});
