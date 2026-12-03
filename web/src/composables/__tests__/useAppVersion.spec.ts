import { describe, expect, it, vi } from "vitest";

vi.mock("@/api/aegis", () => ({
  getSystemVersion: vi.fn().mockResolvedValue({
    service: "aegis-api",
    version: "0.1.0",
    git_commit: "aaa1111",
    build_time: "2026-12-03T06:00:00Z"
  })
}));

import { isRemoteVersionNewer } from "../useAppVersion";

describe("useAppVersion.isRemoteVersionNewer", () => {
  it("detects semver change", () => {
    expect(
      isRemoteVersionNewer(
        { version: "0.1.0", gitCommit: "aaa1111" },
        { version: "0.1.1", git_commit: "bbb2222" }
      )
    ).toBe(true);
  });

  it("detects commit change under same version when not dev", () => {
    expect(
      isRemoteVersionNewer(
        { version: "0.1.0", gitCommit: "aaa1111" },
        { version: "0.1.0", git_commit: "bbb2222" }
      )
    ).toBe(true);
  });

  it("returns false when version and commit match", () => {
    expect(
      isRemoteVersionNewer(
        { version: "0.1.0", gitCommit: "aaa1111" },
        { version: "0.1.0", git_commit: "aaa1111" }
      )
    ).toBe(false);
  });

  it("ignores dev commit differences under same version", () => {
    expect(
      isRemoteVersionNewer(
        { version: "0.1.0", gitCommit: "dev" },
        { version: "0.1.0", git_commit: "bbb2222" }
      )
    ).toBe(false);
  });
});
