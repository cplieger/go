import { afterEach, expect, it, vi } from "vitest";
import { backoff } from "./times.js";

afterEach(() => {
  vi.restoreAllMocks();
});

it("a wait doubles from 500 ms to 30 s, and chance takes up to half of it", () => {
  const random = vi.spyOn(Math, "random").mockReturnValue(0);
  expect([0, 1, 5, 6, 99].map(backoff)).toEqual([500, 1000, 16_000, 30_000, 30_000]);
  random.mockReturnValue(1);
  expect([0, 1, 99].map(backoff)).toEqual([250, 500, 15_000]);
});
