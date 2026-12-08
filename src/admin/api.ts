import { applyPreviewEnabled } from "../lib/previewSettings";
import { applyTelegramEnabled } from "./telegram/availability";

// 管理后台 API 客户端
// 所有请求都带 cookie，401 会抛错让路由守卫跳登录
const BASE = "/admin/api";
export const ADMIN_LOG_REQUEST_TIMEOUT_MS = 15000;

export class UnauthorizedError extends Error {
  constructor() {
    super("unauthorized");
  }
}

export class APIResponseError extends Error {
  constructor(
    readonly status: number,
    message: string
  ) {
    super(message);
    this.name = "APIResponseError";
  }
}

async function request<T>(
  path: string,
  init: RequestInit = {}
): Promise<T> {
  const headers = new Headers(init.headers ?? {});
  if (!(init.body instanceof FormData) && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  const res = await fetch(BASE + path, {
    credentials: "include",
    ...init,
    headers,
  });
  if (res.status === 401) {
    throw new UnauthorizedError();
  }
  if (!res.ok) {
    const text = await res.text().catch(() => "");
    let message = text;
    try {
      const parsed = JSON.parse(text) as { error?: unknown };
      if (typeof parsed.error === "string") message = parsed.error;
    } catch {
      // Keep a plain-text error response as-is.
    }
    throw new APIResponseError(res.status, message || `HTTP ${res.status}`);
  }
  if (res.status === 204) return undefined as T;
  const ct = res.headers.get("content-type") ?? "";
  if (ct.includes("application/json")) {
    return (await res.json()) as T;
  }
  return (await res.text()) as unknown as T;
}

export function login(username: string, password: string) {
  return request<{ ok: boolean; role?: string }>("/login", {
    method: "POST",
    body: JSON.stringify({ username, password }),
  });
}

export function setupStatus() {
  return request<{ required: boolean }>("/setup");
}

export function setupAdmin(username: string, password: string) {
  return request<{ ok: boolean }>("/setup", {
    method: "POST",
    body: JSON.stringify({ username, password }),
  });
}

export function logout() {
  return request<{ ok: boolean }>("/logout", { method: "POST" });
}

export function me() {
  return request<{ authenticated: boolean; role?: string }>("/me");
}

export type UpdateCheck = {
  currentVersion: string;
  latestVersion: string;
  hasUpdate: boolean;
  releaseUrl?: string;
  releaseNotes?: string;
  checkedAt: string;
};

export function checkUpdate() {
  return request<UpdateCheck>("/update/check");
}

// ---------- Runtime logs ----------

export type AdminLogSource = "application" | "http";
export type AdminLogLevel = "info" | "warning" | "error";
export type AdminLogMethod =
  | "GET"
  | "POST"
  | "PUT"
  | "PATCH"
  | "DELETE"
  | "OPTIONS"
  | "HEAD";

export type AdminLogEntry = {
  id: number;
  timestamp: string;
  source: AdminLogSource;
  level: AdminLogLevel;
  method?: AdminLogMethod;
  status?: number;
  path?: string;
  remote?: string;
  bytes?: number;
  elapsed?: string;
  requestId?: string;
  taskId?: string;
  component?: string;
  driveId?: string;
  videoId?: string;
  fileId?: string;
  stage?: string;
  error?: string;
  stack?: string;
  message: string;
};

export type AdminLogSnapshot = {
  entries: AdminLogEntry[];
  matched: number;
  storageBytes: number;
  maxStorageBytes: number;
  nextCursor?: string;
  reset?: boolean;
  hasMore?: boolean;
  writeHealth?: {
    lastError?: string;
    failedWrites: number;
    lastFailureAt?: string;
    lastSuccessAt?: string;
  };
};

export type AdminLogFilters = {
    source?: AdminLogSource;
    level?: AdminLogLevel;
    method?: AdminLogMethod;
    query?: string;
    limit?: number;
    cursor?: string;
    before?: number;
    from?: string;
    to?: string;
};

export function logQueryParams(filters: AdminLogFilters = {}) {
  const params = new URLSearchParams();
  params.set("limit", String(filters.limit ?? 500));
  if (filters.cursor) params.set("cursor", filters.cursor);
  if (filters.source) params.set("source", filters.source);
  if (filters.level) params.set("level", filters.level);
  if (filters.method) params.set("method", filters.method);
  if (filters.query?.trim()) params.set("q", filters.query.trim());
  if (filters.before) params.set("before", String(filters.before));
  if (filters.from) params.set("from", filters.from);
  if (filters.to) params.set("to", filters.to);
  return params;
}

export function listLogs(filters: AdminLogFilters = {}, signal?: AbortSignal) {
  const params = logQueryParams(filters);
  const timeoutController = new AbortController();
  let timedOut = false;
  const abortFromCaller = () => timeoutController.abort();
  if (signal?.aborted) timeoutController.abort();
  else signal?.addEventListener("abort", abortFromCaller, { once: true });
  const timeout = globalThis.setTimeout(() => {
    timedOut = true;
    timeoutController.abort();
  }, ADMIN_LOG_REQUEST_TIMEOUT_MS);

  return request<AdminLogSnapshot>(`/logs?${params.toString()}`, {
    signal: timeoutController.signal,
  })
    .catch((error: unknown) => {
      if (timedOut) throw new Error("日志请求超时，请稍后重试");
      throw error;
    })
    .finally(() => {
      globalThis.clearTimeout(timeout);
      signal?.removeEventListener("abort", abortFromCaller);
    });
}

export async function downloadLogs(filters: AdminLogFilters = {}, signal?: AbortSignal) {
  const params = logQueryParams(filters);
  params.set("download", "1");
  params.delete("cursor");
  params.delete("before");
  const response = await fetch(`${BASE}/logs?${params}`, { credentials: "include", signal });
  if (response.status === 401) throw new UnauthorizedError();
  if (!response.ok) throw new APIResponseError(response.status, "日志导出失败");
  return response.blob();
}

export function clearLogs() {
  return request<{ success: boolean }>("/logs", { method: "DELETE" });
}

// ---------- Full backup / migration restore ----------

export type BackupEstimate = {
  fileCount: number;
  totalBytes: number;
  availableBytes: number;
  requiredBytes: number;
};

export type BackupTask = {
  id: string;
  state: string;
  phase?: string;
  name?: string;
  startedAt: string;
  finishedAt?: string;
  fileCount: number;
  processedFiles: number;
  totalBytes: number;
  processedBytes: number;
  bytesPerSecond: number;
  error?: string;
  cancellable: boolean;
};

export type BackupRecord = {
  id: string;
  name: string;
  size: number;
  sha256?: string;
  createdAt: string;
  verificationStatus: "verified" | "unchecked" | "invalid" | string;
  verificationError?: string;
  imported: boolean;
  appVersion?: string;
  sourceDataRoot?: string;
  fileCount?: number;
  expandedSize?: number;
  included?: string[];
  selection?: BackupSelection;
};

export type BackupList = {
  backups: BackupRecord[];
  current?: BackupTask;
  restoreProgress?: BackupOperationProgress;
  estimate: BackupEstimate;
  restartManaged: boolean;
  pendingRestore: boolean;
};

export type BackupOperationProgress = {
  phase: string;
  processedBytes: number;
  totalBytes: number;
  processedFiles: number;
  totalFiles: number;
};

export type BackupUploadChunk = {
  index: number;
  size: number;
};

export type BackupUploadSession = {
  id: string;
  fileName: string;
  size: number;
  sha256?: string;
  chunkSize: number;
  totalChunks: number;
  received: BackupUploadChunk[];
  state: string;
  progress?: BackupOperationProgress;
  createdAt: string;
  expiresAt: string;
};

export type BackupManifest = {
  formatVersion: number;
  appVersion: string;
  createdAt: string;
  sourceDataRoot: string;
  fileCount: number;
  totalSize: number;
  included: string[];
  selection: BackupSelection;
};

export type BackupSelection = {
  cloudDrives: boolean;
  crawlerScripts: boolean;
  uploadStorage: boolean;
  localStorage: boolean;
  userInfo: boolean;
};

export type RestoreReport = {
  manifest: BackupManifest;
  verificationStatus: string;
  pathRewrites?: string[];
  localStorageWarnings?: string[];
  missingAssets?: string[];
  warnings?: string[];
};

export function listBackups() {
  return request<BackupList>("/backups");
}

export function createBackup(selection?: BackupSelection) {
  return request<BackupTask>("/backups", {
    method: "POST",
    body: selection ? JSON.stringify(selection) : undefined,
  });
}

export function cancelBackup() {
  return request<{ ok: boolean }>("/backups/current/cancel", { method: "POST" });
}

export function deleteBackup(id: string) {
  return request<{ ok: boolean }>(`/backups/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

export function backupDownloadURL(id: string) {
  return `${BASE}/backups/${encodeURIComponent(id)}/download`;
}

export function beginBackupUpload(input: {
  fileName: string;
  size: number;
}) {
  return request<BackupUploadSession>("/backup-uploads", {
    method: "POST",
    body: JSON.stringify(input),
  });
}

export function getBackupUpload(id: string) {
  return request<BackupUploadSession>(`/backup-uploads/${encodeURIComponent(id)}`);
}

export async function putBackupUploadChunk(
  id: string,
  index: number,
  chunk: Blob,
  signal?: AbortSignal
): Promise<BackupUploadSession> {
  const res = await fetch(
    `${BASE}/backup-uploads/${encodeURIComponent(id)}/chunks/${index}`,
    {
      method: "PUT",
      credentials: "include",
      headers: {
        "Content-Type": "application/octet-stream",
      },
      body: chunk,
      signal,
    }
  );
  if (res.status === 401) throw new UnauthorizedError();
  if (!res.ok) {
    const text = await res.text().catch(() => "");
    let message = text;
    try {
      const parsed = JSON.parse(text) as { error?: unknown };
      if (typeof parsed.error === "string") message = parsed.error;
    } catch {
      // Keep plain text.
    }
    throw new Error(message || `HTTP ${res.status}`);
  }
  return (await res.json()) as BackupUploadSession;
}

export function finalizeBackupUpload(id: string, sha256: string) {
  return request<BackupRecord>(
    `/backup-uploads/${encodeURIComponent(id)}/finalize`,
    { method: "POST", body: JSON.stringify({ sha256 }) }
  );
}

export function cancelBackupUpload(id: string) {
  return request<{ ok: boolean }>(`/backup-uploads/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

export function restoreBackup(
  id: string,
  input: { confirmation: string }
) {
  return request<{
    ok: boolean;
    restarting: boolean;
    restartManaged: boolean;
    report: RestoreReport;
  }>(`/backups/${encodeURIComponent(id)}/restore`, {
    method: "POST",
    body: JSON.stringify(input),
  });
}

export type BackupTransferState =
  | "queued"
  | "connecting"
  | "uploading"
  | "finalizing"
  | "retrying"
  | "completed"
  | "failed"
  | "canceled";

export type BackupTransferJob = {
  id: string;
  backupId: string;
  backupName: string;
  targetUrl: string;
  state: BackupTransferState | string;
  size: number;
  sha256: string;
  processedBytes: number;
  bytesPerSecond: number;
  totalRanges?: number;
  processedRanges?: number;
  attempts?: number;
  nextAttemptAt?: string;
  error?: string;
  targetBackupId?: string;
  targetBackupName?: string;
  createdAt: string;
  startedAt?: string;
  updatedAt: string;
  finishedAt?: string;
  cancellable: boolean;
  retryable: boolean;
};

export type BackupReceiveToken = {
  id: string;
  token: string;
  createdAt: string;
  expiresAt: string;
};

export type BackupReceiveTransfer = {
  id: string;
  sourceServerId: string;
  backupId: string;
  backupName: string;
  state: BackupTransferState | string;
  size: number;
  processedBytes: number;
  bytesPerSecond: number;
  createdAt: string;
  updatedAt: string;
  finishedAt?: string;
  targetBackupId?: string;
  error?: string;
  cancellable: boolean;
};

export function listBackupTransfers() {
  return request<BackupTransferJob[]>("/backup-transfers");
}

export function listBackupReceiveTransfers() {
  return request<BackupReceiveTransfer[]>("/backup-receives");
}

export function cancelBackupReceiveTransfer(id: string) {
  return request<void>(`/backup-receives/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

export function createBackupTransfer(
  backupId: string,
  input: { targetUrl: string; receiveToken: string }
) {
  return request<BackupTransferJob>(
    `/backups/${encodeURIComponent(backupId)}/transfers`,
    { method: "POST", body: JSON.stringify(input) }
  );
}

export function cancelBackupTransfer(id: string) {
  return request<BackupTransferJob>(`/backup-transfers/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

export function retryBackupTransfer(id: string) {
  return request<BackupTransferJob>(
    `/backup-transfers/${encodeURIComponent(id)}/retry`,
    { method: "POST" }
  );
}

export function createBackupReceiveToken() {
  return request<BackupReceiveToken>("/backup-receive-tokens", { method: "POST" });
}

// ---------- Tasks & Generation Status ----------

export type DriveGenerationStatus = {
  result?: ScanResult;
  state: string;
  currentTitle?: string;
  queueLength: number;
  cooldownUntil?: string;
  scannedCount: number;
  addedCount: number;
  doneCount: number;
  totalCount: number;
};

// ---------- Crawlers ----------

export type AdminCrawler = {
  id: string;
  name: string;
  kind: "scriptcrawler";
  status: string;
  lastError?: string;
  scriptPath: string;
  scriptSourceUrl?: string;
  proxy?: string;
  targetNew?: string;
  paused: boolean;
  lastCrawlAt?: number;
  scanGenerationStatus?: DriveGenerationStatus;
  thumbnailGenerationStatus?: DriveGenerationStatus;
  previewGenerationStatus?: DriveGenerationStatus;
  fingerprintGenerationStatus?: DriveGenerationStatus;
  thumbnailReadyCount: number;
  thumbnailPendingCount: number;
  thumbnailFailedCount: number;
  teaserReadyCount: number;
  teaserPendingCount: number;
  teaserFailedCount: number;
  fingerprintReadyCount: number;
  fingerprintPendingCount: number;
  fingerprintFailedCount: number;
  totalCrawledCount: number;
  localVideoCount: number;
};

export type UpsertCrawlerInput = {
  id?: string;
  scriptPath: string;
  scriptSourceUrl?: string;
  proxy?: string;
  targetNew?: string;
};

export type ImportCrawlerScriptResult = {
  scriptPath: string;
  name: string;
  sourceUrl?: string;
};

export type CrawlerDryRunItem = {
  title: string;
  sourceId?: string;
  mediaUrl?: string;
  mediaLocalFile?: string;
  thumbnailUrl?: string;
  detailUrl?: string;
};

export type CrawlerDryRunMediaCheck = {
  ok: boolean;
  status?: number;
  contentType?: string;
  contentLengthBytes?: number;
  error?: string;
};

export type CrawlerDryRunResult = {
  ok: boolean;
  items: CrawlerDryRunItem[];
  mediaCheck?: CrawlerDryRunMediaCheck;
  error?: string;
  log?: string[];
  durationMs: number;
};

export function listCrawlers() {
  return request<AdminCrawler[]>("/crawlers");
}

export type CrawlerConfigSaveResult = {
  ok: boolean;
  deferred?: boolean;
  message?: string;
  warning?: string;
  id: string;
};

export function upsertCrawler(body: UpsertCrawlerInput) {
  return request<CrawlerConfigSaveResult>("/crawlers", {
    method: "POST",
    body: JSON.stringify(body),
  });
}

export function importCrawlerScriptFile(file: File) {
  const form = new FormData();
  form.append("file", file);
  return request<ImportCrawlerScriptResult>("/crawlers/import-file", {
    method: "POST",
    body: form,
  });
}

export function importCrawlerScriptURL(url: string) {
  return request<ImportCrawlerScriptResult>("/crawlers/import-url", {
    method: "POST",
    body: JSON.stringify({ url }),
  });
}

export function testCrawlerScript(body: { scriptPath: string; proxy?: string }) {
  return request<CrawlerDryRunResult>("/crawlers/test-script", {
    method: "POST",
    body: JSON.stringify(body),
  });
}

export function runCrawler(id: string) {
  return request<{ ok: boolean; accepted: boolean; message?: string; status?: MaintenanceJobStatus }>(
    `/crawlers/${encodeURIComponent(id)}/run`,
    { method: "POST" }
  );
}

export function stopCrawlerTasks(id: string) {
  return request<{ ok: boolean; stopped: boolean }>(
    `/crawlers/${encodeURIComponent(id)}/tasks/stop`,
    { method: "POST" }
  );
}

export function setCrawlerPaused(id: string, paused: boolean) {
  return request<{ ok: boolean; paused: boolean }>(
    `/crawlers/${encodeURIComponent(id)}/paused`,
    {
      method: "POST",
      body: JSON.stringify({ paused }),
    }
  );
}

export function deleteCrawler(id: string) {
  return request<{ ok: boolean; deletedVideos: number; deletedScript?: boolean; warning?: string }>(`/crawlers/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

// ---------- Videos ----------

export type AdminVideo = {
  id: string;
  driveId: string;
  fileId: string;
  title: string;
  author: string;
  tags: string[];
  tagSources?: Record<string, string>;
  tagEvidence?: Record<string, string>;
  durationSeconds: number;
  size: number;
  ext: string;
  thumbnailUrl: string;
  previewStatus: string;
  views: number;
  favorites: number;
  comments: number;
  likes: number;
  badges: string[];
  description: string;
  publishedAt: string;
  updatedAt: string;
  mediaKind?: "video" | "image" | "audio";
  mimeType?: string;
  width?: number;
  height?: number;
};

export type AdminVideoList = {
  items: AdminVideo[];
  total: number;
  page: number;
  size: number;
};

export function mediaDownloadURL(id: string) {
  return `${BASE}/videos/${encodeURIComponent(id)}/download`;
}

export type AdminVideoListParams = {
  driveId?: string;
  crawlerId?: string;
  sourceKind?: "" | "telegram";
  mediaType?: "" | "all" | "video" | "image";
  createdFrom?: string;
  createdTo?: string;
  durationMinMinutes?: string;
  durationMaxMinutes?: string;
  page?: number;
  size?: number;
  keyword?: string;
};

export function listVideos(
  params: AdminVideoListParams = {}
) {
  const qs = new URLSearchParams();
  if (params.driveId) qs.set("driveId", params.driveId);
  if (params.crawlerId) qs.set("crawlerId", params.crawlerId);
  if (params.sourceKind) qs.set("sourceKind", params.sourceKind);
  if (params.mediaType && params.mediaType !== "all") qs.set("mediaType", params.mediaType);
  if (params.createdFrom) qs.set("createdFrom", params.createdFrom);
  if (params.createdTo) qs.set("createdTo", params.createdTo);
  if (params.durationMinMinutes) qs.set("durationMinMinutes", params.durationMinMinutes);
  if (params.durationMaxMinutes) qs.set("durationMaxMinutes", params.durationMaxMinutes);
  if (params.page) qs.set("page", String(params.page));
  if (params.size) qs.set("size", String(params.size));
  if (params.keyword) qs.set("keyword", params.keyword);
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  return request<AdminVideoList>(`/videos${suffix}`);
}

// 后台视频管理两个标签页的计数。
export type VideoStats = {
  current: number;
  blacklisted: number;
};

export function getVideoStats() {
  return request<VideoStats>("/videos/stats");
}

// 黑名单（被拉黑/手动删除、扫盘不再入库的视频）。原始记录已删除，
// 这里只保留重新发现所需信息和恢复策略；源文件删除成功后记录会被移除。
export type AdminDeletedVideo = {
  id: string;
  driveId: string;
  fileId: string;
  fileName: string;
  size: number;
  reason?: string;
  sourceDeleted: boolean;
  canonicalVideoId?: string;
  canonicalTitle?: string;
  // direct：本地上传这类无法被扫盘/爬取重新发现的来源，取消拉黑时当场重建记录。
  restorePolicy: "none" | "scan" | "crawler" | "direct";
  deletedAt: number;
};

export type AdminBlacklistList = {
  items: AdminDeletedVideo[];
  total: number;
  page: number;
  size: number;
};

export function listBlacklist(
  params: { driveId?: string; page?: number; size?: number; keyword?: string } = {}
) {
  const qs = new URLSearchParams();
  if (params.driveId) qs.set("driveId", params.driveId);
  if (params.page) qs.set("page", String(params.page));
  if (params.size) qs.set("size", String(params.size));
  if (params.keyword) qs.set("keyword", params.keyword);
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  return request<AdminBlacklistList>(`/blacklist${suffix}`);
}

// 允许视频在后续手动/定时任务中重新入库；此操作不会立即触发扫盘或爬取。
export function removeBlacklist(id: string) {
  return request<{ ok: boolean }>(`/blacklist/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}

export type BlacklistSourceDeleteStatus = {
  state: "idle" | "running" | "completed" | "failed" | "canceled";
  running: boolean;
  pending: number;
  total: number;
  processed: number;
  deleted: number;
  skipped: number;
  failed: number;
  currentFile?: string;
  lastError?: string;
  startedAt?: string;
  lastFinishedAt?: string;
};

export function getBlacklistSourceDeleteStatus() {
  return request<BlacklistSourceDeleteStatus>("/blacklist/source-delete/status");
}

export function startBlacklistSourceDelete(
  options: { deleteAllSources?: boolean; ids?: string[] } = { deleteAllSources: true }
) {
  const ids = Array.from(new Set((options.ids ?? []).map((id) => id.trim()).filter(Boolean)));
  const body = options.ids !== undefined ? { ids } : { deleteAllSources: options.deleteAllSources ?? true };
  return request<{
    ok: boolean;
    accepted: boolean;
    message?: string;
    status: BlacklistSourceDeleteStatus;
  }>("/blacklist/source-delete", {
    method: "POST",
    body: JSON.stringify(body),
  });
}

export type UpdateVideoInput = Partial<{
  tags: string[];
  badges: string[];
  description: string;
  thumbnail: string;
  durationSeconds: number;
}>;

export function updateVideo(id: string, body: UpdateVideoInput) {
  return request<AdminVideo>(`/videos/${encodeURIComponent(id)}`, {
    method: "PUT",
    body: JSON.stringify(body),
  });
}

export function batchUpdateVideoTags(input: {
  ids: string[];
  action: "add" | "replace" | "remove";
  tags: string[];
}) {
  return request<{ ok: boolean; updated: number }>("/videos/batch-tags", {
    method: "POST",
    body: JSON.stringify(input),
  });
}

export function deleteVideo(id: string, options: { deleteSource?: boolean } = {}) {
  return request<{ ok: boolean; deletedSource: boolean }>(
    `/videos/${encodeURIComponent(id)}`,
    {
      method: "DELETE",
      body: JSON.stringify({ deleteSource: !!options.deleteSource }),
    }
  );
}

export function regenPreview(id: string) {
  return request<{ ok: boolean }>(
    `/videos/${encodeURIComponent(id)}/regen-preview`,
    { method: "POST" }
  );
}

export type TranscodeTask = {
  videoId: string;
  videoTitle: string;
  status: "idle" | "pending" | "processing" | "completed" | "failed";
  error?: string;
  createdAt?: string;
  startedAt?: string;
  finishedAt?: string;
};

export type TranscodeQueueStatus = {
  active?: TranscodeTask | null;
  pending: TranscodeTask[];
  recent: TranscodeTask[];
};

export function transcodeVideo(id: string) {
  return request<{ ok: boolean; status: string; task: TranscodeTask }>(
    `/videos/${encodeURIComponent(id)}/transcode`,
    { method: "POST" }
  );
}

export function getVideoTranscodeStatus(id: string) {
  return request<TranscodeTask>(
    `/videos/${encodeURIComponent(id)}/transcode`
  );
}

export function getTranscodeQueue() {
  return request<TranscodeQueueStatus>("/videos/transcode/queue");
}

// ---------- Tags ----------

export type AdminTag = {
  id: number;
  label: string;
  matchRules?: {
    keywords?: string[];
    matchAvCode?: boolean;
    avCodePrefixes?: string[];
  };
  source: string;
  count: number;
  crawlerOwned?: boolean;
};

export type TagMatchRules = NonNullable<AdminTag["matchRules"]>;

export async function listTags(): Promise<AdminTag[]> {
  const tags = await request<AdminTag[] | null>("/tags");
  if (tags === null) return [];
  if (!Array.isArray(tags)) {
    throw new Error("Invalid /admin/api/tags response");
  }
  return tags;
}

export function createTag(label: string) {
  return request<{ label: string; classified: number }>("/tags", {
    method: "POST",
    body: JSON.stringify({ label }),
  });
}

export function updateTag(id: number, matchRules: TagMatchRules) {
  return request<{ tag: AdminTag }>(
    `/tags/${encodeURIComponent(String(id))}`,
    {
      method: "PUT",
      body: JSON.stringify({ matchRules }),
    }
  );
}

export function deleteTag(id: number) {
  return request<{ ok: boolean; removedVideos: number }>(
    `/tags/${encodeURIComponent(String(id))}`,
    { method: "DELETE" }
  );
}

// ---------- Settings ----------

export type Theme = "dark" | "pink" | "sky";

export type Settings = {
  theme: Theme;
};

export function getSettings() {
  return request<Settings>("/settings");
}

/**
 * 更新设置。后端按字段存在与否判断是否变更，所以可以传 Partial 局部更新。
 *
 * 例：只切换主题，其它字段保持原状：
 *   updateSettings({ theme: "pink" })
 */
export function updateSettings(body: Partial<Settings>) {
  return request<Settings>("/settings", {
    method: "PUT",
    body: JSON.stringify(body),
  });
}

export type ConfigYAMLDocument = {
  content: string;
  version: string;
};

export type ConfigSaveResult = {
  version: string;
  restartRequired: boolean;
  settings: {
    telegramEnabled: boolean;
    nightlyDisabled: boolean;
    nightlyStartTime: string;
    nightlyTimezone: string;
    previewEnabled: boolean;
    previewConcurrency: number;
    thumbnailConcurrency: number;
    fingerprintConcurrency: number;
  };
};

export class ConfigConflictError extends Error {
  constructor(message = "config.yaml 已被其他操作修改") {
    super(message);
    this.name = "ConfigConflictError";
  }
}

function etagVersion(value: string | null) {
  return (value ?? "").replace(/^W\//, "").replace(/^"|"$/g, "");
}

async function configResponseError(res: Response): Promise<string> {
  const text = await res.text().catch(() => "");
  try {
    const parsed = JSON.parse(text) as { error?: unknown };
    if (typeof parsed.error === "string") return parsed.error;
  } catch {
    // Keep a plain-text response as-is.
  }
  return text || `HTTP ${res.status}`;
}

export async function getConfigYAML(): Promise<ConfigYAMLDocument> {
  const res = await fetch(`${BASE}/config.yaml`, {
    credentials: "include",
    headers: { Accept: "application/yaml" },
    cache: "no-store",
  });
  if (res.status === 401) throw new UnauthorizedError();
  if (!res.ok) throw new Error(await configResponseError(res));
  return {
    content: await res.text(),
    version: etagVersion(res.headers.get("ETag")),
  };
}

export async function updateConfigYAML(
  content: string,
  version: string
): Promise<ConfigSaveResult> {
  const headers = new Headers({
    "Content-Type": "application/yaml; charset=utf-8",
    Accept: "application/json",
  });
  if (version) headers.set("If-Match", `"${version}"`);
  const res = await fetch(`${BASE}/config.yaml`, {
    method: "PUT",
    credentials: "include",
    headers,
    body: content,
  });
  if (res.status === 401) throw new UnauthorizedError();
  if (res.status === 409) {
    throw new ConfigConflictError(await configResponseError(res));
  }
  if (!res.ok) throw new Error(await configResponseError(res));
  const result = (await res.json()) as ConfigSaveResult;
  applyPreviewEnabled(result.settings.previewEnabled);
  applyTelegramEnabled(result.settings.telegramEnabled);
  return result;
}


// ---------- Jobs ----------

export type ScanOutcome = "succeeded" | "partial" | "failed" | "canceled" | "skipped";

export type ScanIssue = { stage: string; message: string };

export type ScanResult = {
  driveId: string;
  state: ScanOutcome;
  startedAt: string;
  finishedAt: string;
  scannedCount: number;
  addedCount: number;
  updatedCount: number;
  duplicateCount: number;
  tombstonedCount: number;
  errorCount: number;
  message?: string;
  issues?: ScanIssue[];
};

/**
 * 扫描所有已配置的存储源，等待新视频资产处理完成后执行全库视频去重。
 * 不触发脚本爬虫或恢复，也不占用当天的定时 nightly 执行标记。
 * 任务已在跑或已排队时，后端会拒绝重复触发。
 */
export type MaintenanceJobStatus = {
  state: "idle" | "queued" | "running" | "running_queued";
  running: boolean;
  queued: boolean;
  startedAt?: string;
  lastFinishedAt?: string;
  outcome?: ScanOutcome;
  scanResults?: ScanResult[];
  issues?: ScanIssue[];
};

export function getScanAllJobStatus() {
  return request<MaintenanceJobStatus>("/jobs/scan-all/status");
}

export function runScanAllJob() {
  return request<{ ok: boolean; accepted: boolean; status: MaintenanceJobStatus; message?: string }>(
    "/jobs/scan-all/run",
    { method: "POST" }
  );
}

export function stopAllTasks() {
  return request<{ ok: boolean; stoppedDrives: number; status: MaintenanceJobStatus }>(
    "/tasks/stop",
    { method: "POST" }
  );
}

// ---------- Users ----------

export type AdminUser = {
  id: number;
  username: string;
  role: string;
  banned: boolean;
  createdAt: number;
};

export function listUsers() {
  return request<AdminUser[]>("/users");
}

export function createUser(body: { username: string; password: string; role: string }) {
  return request<{ ok: boolean; id: number }>("/users", {
    method: "POST",
    body: JSON.stringify(body),
  });
}

export function deleteUser(id: number) {
  return request<{ ok: boolean }>(`/users/${id}`, { method: "DELETE" });
}

export function banUser(id: number) {
  return request<{ ok: boolean }>(`/users/${id}/ban`, { method: "POST" });
}

export function unbanUser(id: number) {
  return request<{ ok: boolean }>(`/users/${id}/unban`, { method: "POST" });
}

export function resetPassword(id: number, password: string) {
  return request<{ ok: boolean }>(`/users/${id}/password`, {
    method: "PUT",
    body: JSON.stringify({ password }),
  });
}

// ---------- Banned IPs ----------

export type BannedIP = {
  ip: string;
  reason: string;
  createdAt: number;
};

export function listBannedIPs() {
  return request<BannedIP[]>("/banned-ips");
}

export function unbanIP(ip: string) {
  return request<{ ok: boolean }>(`/banned-ips/${encodeURIComponent(ip)}`, {
    method: "DELETE",
  });
}

// Telegram imports use the same authenticated administrator API as settings.
export type TelegramConfig = {
  enabled: boolean;
  apiBaseUrl: string;
  allowedUserIds: number[];
  siteBaseUrl: string;
  maxFileSizeBytes: number;
  maxPendingJobs: number;
  fetchTimeoutSeconds: number;
  uploadDriveId: string;
  uploadDirectory: string;
};
export type TelegramStatus = {
  enabled: boolean;
  connection: {
    enabled: boolean; state: string; botId: string; username: string; error: string;
    lastPoll: string; lastMessage: string; cacheAvailableBytes: number;
    diskReserveBytes?: number;
    notificationFailures: number; config: TelegramConfig;
  };
};
export type ImportJob = {
  id: string; state: string; title?: string; sourceKind: string; stage: string;
  bytesDownloaded: number; totalBytes: number; error?: string;
  createdAt: string; videoHref?: string; canCancel: boolean; canRetry: boolean;
  cancelRequested?: boolean; sequence: string; senderId?: string;
  retryCount: number; nextAttempt: number;
};
export const getTelegramStatus = (signal?: AbortSignal) => request<TelegramStatus>("/telegram/status", { signal });
export const testTelegram = () => request<{username: string}>("/telegram/test", {method: "POST"});
export const prepareTelegramPolling = () => request<void>("/telegram/prepare-polling", {method:"POST"});
export const resumeTelegram = () => request<void>("/telegram/resume", {method:"POST"});
// The Telegram page filters and paginates within this recent record window.
export const listTelegramImports = (limit: number) => request<ImportJob[]>(`/import-jobs?${new URLSearchParams({source: "telegram", limit: String(limit)})}`);
export const cancelImport = (id: string) => request<ImportJob>(`/import-jobs/${encodeURIComponent(id)}/cancel`, {method:"POST"});
export const retryImport = (id: string) => request<void>(`/import-jobs/${encodeURIComponent(id)}/retry`, {method:"POST"});

// ---------- Platform Cookies ----------

export type PlatformCookieStatus = {
  platform: string;
  displayName: string;
  fileName: string;
  configured?: boolean;
  exists?: boolean;
  size: number;
  modTime?: string;
  updatedAt?: string;
  lineCount: number;
  sha256?: string;
  hasBackup: boolean;
};

export type CookieContentResponse = {
  platform: string;
  content: string;
};

export const listCookies = (signal?: AbortSignal) =>
  request<PlatformCookieStatus[]>("/cookies", { signal });

export const getCookieContent = (platform: string, signal?: AbortSignal) =>
  request<CookieContentResponse>(`/cookies/${encodeURIComponent(platform)}`, { signal });

export const saveCookieContent = (platform: string, content: string) =>
  request<{ platform: string; status: string }>(`/cookies/${encodeURIComponent(platform)}`, {
    method: "PUT",
    body: JSON.stringify({ content }),
  });

export const uploadCookieFile = (platform: string, file: File) => {
  const formData = new FormData();
  formData.append("file", file);
  return request<{ platform: string; status: string }>(`/cookies/${encodeURIComponent(platform)}/upload`, {
    method: "POST",
    body: formData,
  });
};

export const deleteCookie = (platform: string) =>
  request<{ platform: string; status: string }>(`/cookies/${encodeURIComponent(platform)}`, {
    method: "DELETE",
  });

export const restoreCookie = (platform: string) =>
  request<{ platform: string; status: string }>(`/cookies/${encodeURIComponent(platform)}/restore`, {
    method: "POST",
  });

