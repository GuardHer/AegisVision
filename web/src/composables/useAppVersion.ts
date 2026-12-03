import { onMounted, onUnmounted, ref, h } from "vue";
import { ElButton, ElNotification } from "element-plus";
import { getSystemVersion, type SystemVersionInfo } from "@/api/aegis";

export interface WebVersionManifest {
  version: string;
  git_commit?: string;
  build_time?: string;
}

const POLL_INTERVAL_MS = 60_000;

const apiVersion = ref("");
const apiCommit = ref("");
const apiBuildTime = ref("");
const updateAvailable = ref(false);
const latestWebVersion = ref("");

let initialized = false;
let notifiedKey = "";
let timer: ReturnType<typeof setInterval> | null = null;
let consumers = 0;

function currentWebInfo(): { version: string; gitCommit: string; buildTime: string } {
  const info = typeof __APP_INFO__ !== "undefined" ? __APP_INFO__ : undefined;
  return {
    version: info?.pkg?.version || "0.1.0",
    gitCommit: info?.gitCommit || "dev",
    buildTime: info?.lastBuildTime || ""
  };
}

export function isRemoteVersionNewer(
  current: { version: string; gitCommit: string },
  remote: WebVersionManifest
): boolean {
  if (!remote || !remote.version) return false;
  if (remote.version !== current.version) return true;
  if (
    remote.git_commit &&
    remote.git_commit !== "dev" &&
    current.gitCommit &&
    current.gitCommit !== "dev" &&
    remote.git_commit !== current.gitCommit
  ) {
    return true;
  }
  return false;
}

export async function checkWebUpdate(
  onNotify?: (latestVersion: string) => void
): Promise<boolean> {
  try {
    const resp = await fetch(`/version.json?t=${Date.now()}`, {
      cache: "no-store",
      headers: { "Cache-Control": "no-cache" }
    });
    if (!resp.ok) return false;
    const remote = (await resp.json()) as WebVersionManifest;
    const cur = currentWebInfo();
    if (!isRemoteVersionNewer(cur, remote)) {
      return false;
    }
    updateAvailable.value = true;
    latestWebVersion.value = remote.version;
    const key = `${remote.version}@${remote.git_commit ?? ""}`;
    if (notifiedKey !== key) {
      notifiedKey = key;
      onNotify?.(remote.version);
    }
    return true;
  } catch {
    return false;
  }
}

async function fetchBackendVersion(): Promise<void> {
  try {
    const info: SystemVersionInfo = await getSystemVersion();
    if (info?.version) {
      apiVersion.value = info.version;
      apiCommit.value = info.git_commit || "";
      apiBuildTime.value = info.build_time || "";
    }
  } catch {
    // Non-blocking: backend may be rolling over or not yet reachable
  }
}

export function useAppVersion(opts?: {
  notifyTitle?: string;
  notifyMessage?: (ver: string) => string;
  reloadLabel?: string;
}) {
  const cur = currentWebInfo();
  const webVersion = ref(cur.version);
  const webCommit = ref(cur.gitCommit);
  const webBuildTime = ref(cur.buildTime);

  const showUpdateToast = (latestVer: string) => {
    const title = opts?.notifyTitle ?? "发现新版本";
    const msg =
      opts?.notifyMessage?.(latestVer) ??
      `前端已在线更新至 v${latestVer}，点击刷新以加载最新界面（当前视频监控不会中断）。`;
    const btnLabel = opts?.reloadLabel ?? "立即刷新";
    ElNotification({
      title,
      type: "info",
      duration: 0,
      position: "bottom-right",
      message: h("div", { class: "flex flex-col gap-2" }, [
        h("div", { class: "text-xs leading-5" }, msg),
        h("div", [
          h(
            ElButton,
            {
              type: "primary",
              size: "small",
              onClick: () => window.location.reload()
            },
            () => btnLabel
          )
        ])
      ])
    });
  };

  const handleVisibility = () => {
    if (document.visibilityState === "visible") {
      void checkWebUpdate(showUpdateToast);
    }
  };

  onMounted(() => {
    consumers += 1;
    if (!initialized) {
      initialized = true;
      void fetchBackendVersion();
      void checkWebUpdate(showUpdateToast);
      timer = setInterval(() => {
        void checkWebUpdate(showUpdateToast);
      }, POLL_INTERVAL_MS);
      document.addEventListener("visibilitychange", handleVisibility);
    }
  });

  onUnmounted(() => {
    consumers = Math.max(0, consumers - 1);
    if (consumers === 0 && timer) {
      clearInterval(timer);
      timer = null;
      initialized = false;
      document.removeEventListener("visibilitychange", handleVisibility);
    }
  });

  return {
    webVersion,
    webCommit,
    webBuildTime,
    apiVersion,
    apiCommit,
    apiBuildTime,
    updateAvailable,
    latestWebVersion,
    reloadPage: () => window.location.reload()
  };
}
