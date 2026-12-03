import { describe, expect, it } from "vitest";
import { classifyLogLine, parseUpgradeProgress } from "../upgradeProgress";
import type { UpgradeJobState } from "@/api/aegis";

describe("parseUpgradeProgress", () => {
  it("tracks active step while upgrade is running", () => {
    const job: UpgradeJobState = {
      id: "job-1",
      action: "upgrade",
      target_version: "0.1.2",
      status: "running",
      started_at: "2026-12-03T08:00:00Z",
      logs: [
        "[2026-12-03 16:43:42] Extracting upgrade bundle /opt/aegis/bundles/aegisvision-0.1.2-upgrade.tar.gz...",
        "[2026-12-03 16:43:43] Bundle verified: AegisVision v0.1.2",
        "[2026-12-03 16:43:43] Loading Go service images into local Docker daemon...",
        "Loaded image: aegisvision/aegis-api:0.1.2",
        "[2026-12-03 16:43:43] Backing up PostgreSQL to /opt/aegis/backups/pg.sql.gz...",
        "[2026-12-03 16:43:44] Running one-shot database migration using aegis-api:0.1.2...",
        "[2026-12-03 16:43:44] Rolling out application stack 'aegis-app' to v0.1.2 (order: start-first)..."
      ]
    };

    const res = parseUpgradeProgress(job);
    expect(res.steps).toHaveLength(6);
    expect(res.steps[0].status).toBe("finish");
    expect(res.steps[1].status).toBe("finish");
    expect(res.steps[2].status).toBe("finish");
    expect(res.steps[3].status).toBe("finish");
    expect(res.steps[4].status).toBe("process");
    expect(res.steps[4].timestamp).toBe("16:43:44");
    expect(res.steps[5].status).toBe("wait");
    expect(res.percent).toBeGreaterThan(60);
    expect(res.percent).toBeLessThan(95);
  });

  it("marks all steps finish and 100% when succeeded", () => {
    const job: UpgradeJobState = {
      id: "job-2",
      action: "upgrade",
      target_version: "0.1.2",
      status: "succeeded",
      started_at: "2026-12-03T08:00:00Z",
      logs: ["[OK] job completed successfully."]
    };

    const res = parseUpgradeProgress(job);
    expect(res.percent).toBe(100);
    expect(res.steps.every(s => s.status === "finish")).toBe(true);
  });

  it("marks current step error when failed during rollback", () => {
    const job: UpgradeJobState = {
      id: "job-3",
      action: "rollback",
      target_version: "0.1.0",
      status: "failed",
      started_at: "2026-12-03T08:00:00Z",
      error: "exit status 1",
      logs: [
        "[2026-12-03 16:45:00] Rolling back AegisVision from v0.1.2 -> v0.1.0...",
        "[2026-12-03 16:45:02] Waiting for Swarm services in stack 'aegis-app' to converge to v0.1.0...",
        "[ERROR] job failed: exit status 1"
      ]
    };

    const res = parseUpgradeProgress(job);
    expect(res.steps).toHaveLength(3);
    expect(res.steps[0].status).toBe("finish");
    expect(res.steps[1].status).toBe("error");
    expect(res.steps[2].status).toBe("wait");
  });

  it("classifies log tones accurately", () => {
    expect(classifyLogLine("[ERROR] SHA256 mismatch")).toBe("error");
    expect(classifyLogLine("[OK] job completed successfully.")).toBe("success");
    expect(classifyLogLine("Warning: previous web release not found")).toBe("warn");
    expect(classifyLogLine("Loaded image: aegisvision/aegis-api:0.1.2")).toBe("info");
    expect(classifyLogLine("plain output")).toBe("default");
  });
});
