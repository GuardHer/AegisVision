import type { UpgradeJobState } from "@/api/aegis";

export type StepStatus = "wait" | "process" | "finish" | "error";

export interface UpgradeTimelineStep {
  key: string;
  labelKey: string;
  status: StepStatus;
  timestamp?: string;
  detail?: string;
}

export interface UpgradeProgressSummary {
  percent: number;
  steps: UpgradeTimelineStep[];
}

interface StepMatcher {
  key: string;
  labelKey: string;
  startPatterns: RegExp[];
  donePatterns: RegExp[];
}

const UPGRADE_MATCHERS: StepMatcher[] = [
  {
    key: "verify",
    labelKey: "aegis.upgrade.stepVerify",
    startPatterns: [/Extracting upgrade bundle/i, /starting upgrade/i],
    donePatterns: [/Bundle verified/i]
  },
  {
    key: "images",
    labelKey: "aegis.upgrade.stepLoadImages",
    startPatterns: [/Loading Go service images/i, /Loaded image:/i],
    donePatterns: [/Backing up PostgreSQL/i, /skipping pre-upgrade dump/i, /Running one-shot database migration/i]
  },
  {
    key: "backup",
    labelKey: "aegis.upgrade.stepBackupDb",
    startPatterns: [/Backing up PostgreSQL/i, /skipping pre-upgrade dump/i],
    donePatterns: [/Running one-shot database migration/i, /Rolling out application stack/i]
  },
  {
    key: "migrate",
    labelKey: "aegis.upgrade.stepMigrateDb",
    startPatterns: [/Running one-shot database migration/i],
    donePatterns: [/database migrations applied/i, /Rolling out application stack/i]
  },
  {
    key: "rollout",
    labelKey: "aegis.upgrade.stepRolloutServices",
    startPatterns: [/Rolling out application stack/i, /Updating service/i, /Waiting for Swarm services/i],
    donePatterns: [/All 5 Go services converged/i]
  },
  {
    key: "web",
    labelKey: "aegis.upgrade.stepSwitchWeb",
    startPatterns: [/Frontend atomically switched/i],
    donePatterns: [/Upgrade to AegisVision .* completed/i, /\[OK\] job completed/i]
  }
];

const ROLLBACK_MATCHERS: StepMatcher[] = [
  {
    key: "prepare",
    labelKey: "aegis.upgrade.stepRollbackPrepare",
    startPatterns: [/starting rollback/i, /Rolling back AegisVision/i],
    donePatterns: [/Waiting for Swarm services/i, /Updating service/i]
  },
  {
    key: "rollout",
    labelKey: "aegis.upgrade.stepRollbackServices",
    startPatterns: [/Updating service/i, /Waiting for Swarm services/i],
    donePatterns: [/All 5 Go services converged/i]
  },
  {
    key: "web",
    labelKey: "aegis.upgrade.stepRollbackWeb",
    startPatterns: [/Frontend atomically reverted/i],
    donePatterns: [/Rollback to AegisVision .* completed/i, /\[OK\] job completed/i]
  }
];

const TIMESTAMP_RE = /^\[(\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2})\]\s*(.*)$/;

export function extractLogTimestamp(line: string): { timestamp?: string; message: string } {
  const m = line.match(TIMESTAMP_RE);
  if (!m) return { message: line };
  return { timestamp: m[1].slice(11), message: m[2] };
}

export function parseUpgradeProgress(job: UpgradeJobState | null): UpgradeProgressSummary {
  if (!job) {
    return { percent: 0, steps: [] };
  }

  const matchers = job.action === "rollback" ? ROLLBACK_MATCHERS : UPGRADE_MATCHERS;
  const logs = job.logs ?? [];

  let highestStarted = -1;
  let highestDone = -1;
  const stepTimestamps: Record<string, string | undefined> = {};
  const stepDetails: Record<string, string | undefined> = {};

  for (const rawLine of logs) {
    const { timestamp, message } = extractLogTimestamp(rawLine);
    matchers.forEach((m, idx) => {
      if (m.startPatterns.some(re => re.test(rawLine))) {
        if (idx > highestStarted) highestStarted = idx;
        if (timestamp && !stepTimestamps[m.key]) stepTimestamps[m.key] = timestamp;
        stepDetails[m.key] = message.trim();
      }
      if (m.donePatterns.some(re => re.test(rawLine))) {
        if (idx > highestDone) highestDone = idx;
        if (idx > highestStarted) highestStarted = idx;
        if (timestamp) stepTimestamps[m.key] = timestamp;
      }
    });
  }

  const steps: UpgradeTimelineStep[] = matchers.map((m, idx) => {
    let status: StepStatus = "wait";
    if (job.status === "succeeded") {
      status = "finish";
    } else if (job.status === "failed") {
      const failIdx = highestStarted >= 0 ? highestStarted : 0;
      if (idx < failIdx || idx <= highestDone) {
        status = "finish";
      } else if (idx === failIdx) {
        status = "error";
      } else {
        status = "wait";
      }
    } else {
      // running
      const activeIdx = Math.max(0, highestStarted);
      if (idx <= highestDone || idx < activeIdx) {
        status = "finish";
      } else if (idx === activeIdx) {
        status = "process";
      } else {
        status = "wait";
      }
    }

    return {
      key: m.key,
      labelKey: m.labelKey,
      status,
      timestamp: stepTimestamps[m.key],
      detail: stepDetails[m.key]
    };
  });

  if (job.status === "succeeded") {
    return { percent: 100, steps };
  }

  const finishedCount = steps.filter(s => s.status === "finish").length;
  const processingCount = steps.filter(s => s.status === "process").length;
  const rawPct = Math.round(((finishedCount + processingCount * 0.45) / steps.length) * 100);
  const percent = job.status === "failed" ? Math.min(95, Math.max(10, rawPct)) : Math.min(96, Math.max(6, rawPct));

  return { percent, steps };
}

export type LogTone = "default" | "success" | "error" | "warn" | "info";

export function classifyLogLine(line: string): LogTone {
  if (/\[ERROR\]|job failed|failed:|mismatch|Timed out/i.test(line)) return "error";
  if (/\[OK\]|completed|converged|verified|applied successfully|switched|reverted/i.test(line)) {
    return "success";
  }
  if (/Warning:|skipping|rollback/i.test(line)) return "warn";
  if (/Loaded image:|Updating service|Rolling out|Extracting|Loading Go|Backing up|Running one-shot/i.test(line)) {
    return "info";
  }
  return "default";
}
