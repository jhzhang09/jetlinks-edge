import http from './http'

// ===== Auth =====
export interface LoginReq { username: string; password: string }
export interface LoginResp { token: string; user: { id: string; username: string; role: string }; ttlSec: number }

export function login(req: LoginReq) {
  return http.post<LoginResp, LoginResp>('/auth/login', req).then((r: any) => r.data as LoginResp)
}

export function me() {
  return http.get('/auth/me').then((r: any) => r.data)
}

export function changePassword(req: { oldPassword: string; newPassword: string }) {
  return http.post('/auth/password', req).then((r: any) => r.data)
}

export function logout() {
  return http.post('/auth/logout').then((r: any) => r.data)
}

// ===== Users (RBAC) =====
export type UserRole = 'admin' | 'viewer'
export interface UserRecord {
  id: string
  username: string
  role: UserRole
  createdAt?: string
  updatedAt?: string
}

export function listUsers() {
  return http.get('/users').then((r: any) => r.data as { items: UserRecord[] })
}

export function createUser(req: { username: string; password: string; role: UserRole }) {
  return http.post('/users', req).then((r: any) => r.data as UserRecord)
}

export function updateUser(id: string, req: { role?: UserRole; password?: string }) {
  return http.put(`/users/${encodeURIComponent(id)}`, req).then((r: any) => r.data as UserRecord)
}

export function deleteUser(id: string) {
  return http.delete(`/users/${encodeURIComponent(id)}`).then((r: any) => r.data as { deleted: string })
}

// ===== Drivers / North =====
export function listDrivers() {
  return http.get('/drivers').then((r: any) => r.data as { items: string[] })
}

export type ConfigFieldType = 'text' | 'password' | 'number' | 'boolean' | 'select' | 'textarea'
export interface ConfigOption { label: string; value: any }
export interface ConfigField {
  key: string
  label: string
  type: ConfigFieldType
  required?: boolean
  defaultValue?: any
  placeholder?: string
  description?: string
  min?: number
  max?: number
  step?: number
  options?: ConfigOption[]
}
export interface ExtensionDescriptor {
  type: string
  name: string
  description?: string
  version: string
	  runtime?: 'builtin' | 'external-process'
	  protocolVersion?: string
  capabilities?: string[]
  connectionSchema?: ConfigField[]
  tagSchema?: ConfigField[]
  configSchema?: ConfigField[]
  bindingSchema?: ConfigField[]
}

export interface ExternalPlugin {
  kind: 'driver' | 'north'
  manifest: string
  command: string
  descriptor: ExtensionDescriptor
}

export interface PluginChangeSet {
  driverTypes: string[]
  northTypes: string[]
  removedDriverTypes: string[]
  removedNorthTypes: string[]
}

export function listExternalPlugins() {
  return http.get('/plugins').then((r: any) => r.data as { directory: string; items: ExternalPlugin[]; errors?: Record<string, string>; allowUpload?: boolean })
}

export function reloadExternalPlugins() {
  return http.post('/plugins/reload').then((r: any) => r.data as { changes: PluginChangeSet; items: ExternalPlugin[]; errors?: Record<string, string> })
}

export function uploadExternalPlugin(file: File) {
  const form = new FormData()
  form.append('file', file)
  return http.post('/plugins/upload', form, {
    headers: { 'Content-Type': 'multipart/form-data' }
  }).then((r: any) => r.data as { installed: ExternalPlugin; changes: PluginChangeSet; items: ExternalPlugin[]; errors?: Record<string, string> })
}

export function deleteExternalPlugin(manifest: string) {
  return http.delete(`/plugins/${encodeURIComponent(manifest)}`).then((r: any) => r.data as { removed: string; changes: PluginChangeSet; items: ExternalPlugin[]; errors?: Record<string, string> })
}
export function listDriverExtensions() {
  return http.get('/extensions/drivers').then((r: any) => r.data as { items: ExtensionDescriptor[] })
}
export function listNorthExtensions() {
  return http.get('/extensions/north-apps').then((r: any) => r.data as { items: ExtensionDescriptor[] })
}
export function configDefaults(schema: ConfigField[] = [], current: Record<string, any> = {}) {
  const result = { ...current }
  for (const field of schema) {
    if (result[field.key] === undefined && field.defaultValue !== undefined) result[field.key] = field.defaultValue
  }
  return result
}

// ===== North Apps =====
export interface NorthApp {
  id: string
  name: string
  description?: string
  type: string
  enabled: boolean
  config: Record<string, any>
  createdAt?: string
  updatedAt?: string
}

export interface NorthAppStatus {
  id: string
  name: string
  type: string
  enabled: boolean
  running: boolean
  connected: boolean
  lastError?: string
  stats?: Record<string, number>
  lastTime?: string
}

export function listNorthApps() {
  return http.get('/north-apps').then((r: any) => r.data as { items: NorthAppStatus[]; types: string[] })
}
export function getNorthApp(id: string) {
  return http.get(`/north-apps/${id}`).then((r: any) => r.data as NorthApp)
}
export function createNorthApp(n: Partial<NorthApp>) {
  return http.post('/north-apps', n).then((r: any) => r.data as NorthApp)
}
export function updateNorthApp(id: string, n: Partial<NorthApp>) {
  return http.put(`/north-apps/${id}`, { ...n, id }).then((r: any) => r.data as NorthApp)
}
export function deleteNorthApp(id: string) {
  return http.delete(`/north-apps/${id}`).then((r: any) => r.data)
}
export function reloadNorthApp(id: string) {
  return http.post(`/north-apps/${id}/reload`).then((r: any) => r.data)
}

export interface NorthQueueItem {
  id: number
  groupId: string
  productId?: string
  deviceId?: string
  type: string
  sizeBytes: number
  createdAt: string
  timestamp: string
}

export interface NorthQueueSnapshot {
  appId: string
  running: boolean
  connected: boolean
  diskEnabled: boolean
  diskDepth: number
  diskBytes: number
  memoryQueued: number
  enqueued: number
  delivered: number
  failed: number
  dropped: number
  diskSpilled: number
  diskReplayed: number
  oldestAt?: string
  newestAt?: string
  items: NorthQueueItem[]
}

export interface NorthQueueFlushResult {
  replayed: number
  remaining: number
  connected: boolean
}

export function getNorthAppQueue(id: string, limit = 50) {
  return http
    .get(`/north-apps/${encodeURIComponent(id)}/queue`, { params: { limit } })
    .then((r: any) => r.data as NorthQueueSnapshot)
}

export function flushNorthAppQueue(id: string) {
  return http
    .post(`/north-apps/${encodeURIComponent(id)}/queue/flush`)
    .then((r: any) => r.data as NorthQueueFlushResult)
}

export function clearNorthAppQueue(id: string) {
  return http
    .delete(`/north-apps/${encodeURIComponent(id)}/queue`)
    .then((r: any) => r.data as { appId: string; deleted: number })
}

// ===== Connections =====
export interface Connection {
  id: string
  name: string
  description?: string
  driver: string
  enabled: boolean
  config: Record<string, any>
  createdAt?: string
  updatedAt?: string
}

export function listConnections() {
  return http.get('/connections').then((r: any) => r.data as { items: Connection[] })
}
export function getConnection(id: string) {
  return http.get(`/connections/${id}`).then((r: any) => r.data as Connection)
}
export function createConnection(c: Partial<Connection>) {
  return http.post('/connections', c).then((r: any) => r.data as Connection)
}
export function updateConnection(id: string, c: Partial<Connection>) {
  return http.put(`/connections/${id}`, { ...c, id }).then((r: any) => r.data as Connection)
}
export function deleteConnection(id: string) {
  return http.delete(`/connections/${id}`).then((r: any) => r.data)
}
export function listConnectionDrivers() {
  return http.get('/connections/drivers').then((r: any) => r.data as { items: string[] })
}

// ===== Groups =====
export interface DeviceConfig {
  productId: string
  deviceId: string
  secureKey?: string
}

export interface Group {
  id: string
  name: string
  description?: string
  connectionId: string
  driver?: string
  intervalMs: number
  config: Record<string, any>
  enabled: boolean
  mode?: 'poll' | 'subscribe'
  northAppId?: string
  bindings?: GroupNorthAppBinding[]
  device: DeviceConfig
  tags?: Tag[]
}

export function listGroups() {
  return http.get('/groups').then((r: any) => r.data as { items: Group[] })
}
export function getGroup(id: string) {
  return http.get(`/groups/${id}`).then((r: any) => r.data as Group)
}
export function createGroup(g: Partial<Group>) {
  return http.post('/groups', g).then((r: any) => r.data as Group)
}
export function updateGroup(id: string, g: Partial<Group>) {
  return http.put(`/groups/${id}`, { ...g, id }).then((r: any) => r.data as Group)
}
export function deleteGroup(id: string) {
  return http.delete(`/groups/${id}`).then((r: any) => r.data)
}
export function reloadGroup(id: string) {
  return http.post(`/groups/${id}/reload`).then((r: any) => r.data)
}

// ===== Tags =====
export interface Tag {
  id: string
  groupId: string
  name: string
  address: string
  type: string
  byteOrder: string
  bit: number
  decimal: number
  bias?: number
  precision: number
  deadband?: number
  reportOnChange?: boolean
  minReportIntervalMs?: number
  valueMap?: Record<string, string>
  writeMin?: number | null
  writeMax?: number | null
  access: 'ro' | 'wo' | 'rw'
  description?: string
  config: Record<string, any>
}

export interface TagWriteOptions {
  readBack?: boolean
  pulseMs?: number
  pulseReset?: any
}

export interface TagWriteResponse {
  id: string
  written: boolean
  value: any
  pulseMs?: number
  resetValue?: any
  readBack?: {
    tagId: string
    name: string
    value: any
    quality: string
    time: string
    error?: string
  }
  readBackError?: string
}

export function listTags(groupId: string) {
  return http.get(`/groups/${groupId}/tags`).then((r: any) => r.data as { items: Tag[] })
}
export function createTag(groupId: string, t: Partial<Tag>) {
  return http.post(`/groups/${groupId}/tags`, t).then((r: any) => r.data as Tag)
}
export function updateTag(id: string, t: Partial<Tag>) {
  return http.put(`/tags/${id}`, { ...t, id }).then((r: any) => r.data as Tag)
}
export function deleteTag(id: string) {
  return http.delete(`/tags/${id}`).then((r: any) => r.data)
}
export function readTag(id: string) {
  return http.post(`/tags/${id}/read`).then((r: any) => r.data)
}
export function writeTag(id: string, value: any, options?: TagWriteOptions) {
  return http.post(`/tags/${id}/write`, { value, ...(options || {}) }).then((r: any) => r.data as TagWriteResponse)
}
export function lastValues(groupId: string) {
  return http.get(`/groups/${groupId}/values`).then((r: any) => r.data as Record<string, { value: any; raw?: any; quality: string; error?: string; time: string }>)
}

export function testConnection(body: { id?: string; driver?: string; config?: Record<string, any> }) {
  return http.post('/connections/test', body).then((r: any) => r.data as { connected: boolean; latencyMs: number; error?: string })
}

export interface HistorySample {
  id: number
  groupId: string
  tagId: string
  name: string
  value: any
  quality: string
  error?: string
  sampledAt: string
}

export interface HistoryQuery {
  tagId?: string
  tagName?: string
  quality?: string
  from?: string
  to?: string
  limit?: number
}

function buildHistoryParams(params: number | HistoryQuery = 200) {
  const query: Record<string, string | number> = {}
  if (typeof params === 'number') {
    query.limit = params
  } else {
    query.limit = params.limit ?? 200
    if (params.tagId?.trim()) query.tagId = params.tagId.trim()
    if (params.tagName?.trim()) query.tagName = params.tagName.trim()
    if (params.quality?.trim()) query.quality = params.quality.trim()
    if (params.from?.trim()) query.from = params.from.trim()
    if (params.to?.trim()) query.to = params.to.trim()
  }
  return query
}

export function listHistory(groupId: string, params: number | HistoryQuery = 200) {
  return http
    .get(`/groups/${encodeURIComponent(groupId)}/history`, { params: buildHistoryParams(params) })
    .then((r: any) => r.data as { items: HistorySample[] })
}

export async function downloadExportHistory(
  groupId: string,
  params: HistoryQuery = {},
  format: 'csv' | 'json' = 'csv'
) {
  const query = buildHistoryParams({ ...params, limit: params.limit ?? 2000 })
  query.format = format
  const resp = await http.get(`/groups/${encodeURIComponent(groupId)}/history/export`, {
    params: query,
    responseType: 'blob'
  })
  const blob = resp.data instanceof Blob ? resp.data : new Blob([resp.data])
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `history-${groupId}.${format}`
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(url)
}

export interface AuditEntry {
  id: number
  time: string
  username: string
  role: string
  method: string
  path: string
  status: number
  clientIp: string
}

export interface AuditQuery {
  limit?: number
  username?: string
  method?: string
  path?: string
  status?: number
}

export function listAudits(params: number | AuditQuery = 100) {
  const query: Record<string, string | number> = {}
  if (typeof params === 'number') {
    query.limit = params
  } else {
    query.limit = params.limit ?? 100
    if (params.username?.trim()) query.username = params.username.trim()
    if (params.method?.trim()) query.method = params.method.trim()
    if (params.path?.trim()) query.path = params.path.trim()
    if (params.status && params.status > 0) query.status = params.status
  }
  return http.get('/audit', { params: query }).then((r: any) => r.data as { items: AuditEntry[] })
}

// ===== Status =====
export function status() {
  return http.get('/status').then((r: any) => r.data)
}

export interface OperationGroup {
  id: string
  name: string
  driver: string
  enabled: boolean
  connectionId: string
  northAppId?: string
  intervalMs: number
  running: boolean
  connected: boolean
  lastError?: string
  lastTime?: string
  stats?: Record<string, number>
  valueCount: number
  deviceId?: string
  description?: string
}

export interface OperationAlarm {
  id: string
  sourceType: 'group' | 'north' | 'tag'
  sourceId: string
  sourceName: string
  severity: 'critical' | 'warning'
  message: string
  time?: string
  route: string
}

export interface OperationValue {
  groupId: string
  groupName: string
  tagId: string
  name: string
  value: any
  quality: 'good' | 'bad' | 'uncertain'
  time: string
  error?: string
}

export interface OperationRuntime {
  version?: string
  nodeId: string
  goroutines: number
  memoryAllocBytes: number
  memorySysBytes: number
  memoryUsedPercent: number
  uptimeSeconds: number
  eventBusDropped?: number
}

export interface OperationConnection {
  id: string
  name: string
  driver: string
  enabled: boolean
  running: boolean
  connected: boolean
  lastError?: string
  lastTime?: string
}

export interface OperationsView {
  generatedAt: string
  startTime: string
  runtime: OperationRuntime
  connections: OperationConnection[]
  groups: OperationGroup[]
  northApps: NorthAppStatus[]
  driverPlugins: ExtensionDescriptor[]
  northPlugins: ExtensionDescriptor[]
  alarms: OperationAlarm[]
  recentValues: OperationValue[]
}

export function operations() {
  return http.get('/operations').then((r: any) => r.data as OperationsView)
}

export function browseOPCUA(groupId: string, nodeId?: string) {
  return http.get(`/groups/${groupId}/opcua/browse`, { params: { nodeId } }).then((r: any) => r.data as { items: any[] })
}

// ==================== Phase 3: Bindings, Templates, Batch Tags, Config I/O, Alarms, Rules, SSE, Trace ====================

export interface GroupNorthAppBinding {
  groupId: string
  northAppId: string
  config?: Record<string, any>
  createdAt?: string
}

export function listBindings(params?: { groupId?: string; northAppId?: string }) {
  return http.get('/bindings', { params }).then((r: any) => (r.data.items || []) as GroupNorthAppBinding[])
}

export function saveBinding(data: { groupId: string; northAppId: string; config?: Record<string, any> }) {
  return http.post('/bindings', data).then((r: any) => r.data as GroupNorthAppBinding)
}

export function updateBinding(groupId: string, northAppId: string, config: Record<string, any>) {
  return http
    .put(`/bindings/${encodeURIComponent(groupId)}/${encodeURIComponent(northAppId)}`, { config })
    .then((r: any) => r.data as GroupNorthAppBinding)
}

export function deleteBinding(groupId: string, northAppId: string) {
  return http
    .delete(`/bindings/${encodeURIComponent(groupId)}/${encodeURIComponent(northAppId)}`)
    .then((r: any) => r.data as { groupId: string; northAppId: string; deleted: boolean })
}

export interface TemplateTag {
  name: string
  address: string
  type: string
  byteOrder?: string
  bit?: number
  decimal?: number
  bias?: number
  precision?: number
  deadband?: number
  reportOnChange?: boolean
  minReportIntervalMs?: number
  valueMap?: Record<string, string>
  access: 'ro' | 'wo' | 'rw'
  description?: string
  config?: Record<string, any>
}

export interface DeviceTemplate {
  id: string
  name: string
  driver: string
  description?: string
  groupConfig?: Record<string, any>
  tags: TemplateTag[]
  createdAt?: string
  updatedAt?: string
}

export interface ApplyTemplateRequest {
  connectionId: string
  groupId?: string
  name?: string
  description?: string
  mode?: 'poll' | 'subscribe'
  intervalMs?: number
  enabled?: boolean
  northAppId?: string
  bindings?: GroupNorthAppBinding[]
  device?: DeviceConfig
  groupConfig?: Record<string, any>
  addressOffset?: number
}

export interface ApplyTemplateResult {
  group: Group
  tags: Tag[]
}

export function listTemplates() {
  return http.get('/templates').then((r: any) => (r.data.items || []) as DeviceTemplate[])
}

export function getTemplate(id: string) {
  return http.get(`/templates/${encodeURIComponent(id)}`).then((r: any) => r.data as DeviceTemplate)
}

export function createTemplate(data: Partial<DeviceTemplate>) {
  return http.post('/templates', data).then((r: any) => r.data as DeviceTemplate)
}

export function updateTemplate(id: string, data: Partial<DeviceTemplate>) {
  return http.put(`/templates/${encodeURIComponent(id)}`, data).then((r: any) => r.data as DeviceTemplate)
}

export function deleteTemplate(id: string) {
  return http.delete(`/templates/${encodeURIComponent(id)}`).then((r: any) => r.data)
}

export function applyTemplate(id: string, data: ApplyTemplateRequest) {
  return http.post(`/templates/${encodeURIComponent(id)}/apply`, data).then((r: any) => r.data as ApplyTemplateResult)
}

export function saveGroupAsTemplate(groupId: string, data?: { id?: string; name?: string; description?: string }) {
  return http
    .post(`/groups/${encodeURIComponent(groupId)}/save-template`, data || {})
    .then((r: any) => r.data as DeviceTemplate)
}

export interface BatchTagError {
  index: number
  name?: string
  error: string
}

export interface BatchTagsRequest {
  upsert?: Partial<Tag>[]
  deleteIds?: string[]
}

export interface BatchTagsResult {
  upserted: number
  deleted: number
  items: Tag[]
}

export interface ImportTagsResult {
  dryRun?: boolean
  total?: number
  validCount?: number
  invalidCount?: number
  imported?: number
  items?: Tag[]
  errors?: BatchTagError[]
  error?: string
}

export function batchTags(groupId: string, data: BatchTagsRequest) {
  return http.post(`/groups/${encodeURIComponent(groupId)}/tags/batch`, data).then((r: any) => r.data as BatchTagsResult)
}

export function importTags(
  groupId: string,
  payload: File | Partial<Tag>[] | string,
  options?: { dryRun?: boolean; format?: 'csv' | 'json' }
) {
  const params: Record<string, any> = {}
  if (options?.dryRun) params.dryRun = 'true'
  if (options?.format) params.format = options.format

  if (payload instanceof File) {
    const fd = new FormData()
    fd.append('file', payload)
    return http
      .post(`/groups/${encodeURIComponent(groupId)}/tags/import`, fd, {
        params,
        headers: { 'Content-Type': 'multipart/form-data' }
      })
      .then((r: any) => r.data as ImportTagsResult)
  }

  if (Array.isArray(payload)) {
    return http
      .post(`/groups/${encodeURIComponent(groupId)}/tags/import`, payload, { params })
      .then((r: any) => r.data as ImportTagsResult)
  }

  const trimmed = payload.trim()
  const isJson = options?.format === 'json' || trimmed.startsWith('[') || trimmed.startsWith('{')
  return http
    .post(`/groups/${encodeURIComponent(groupId)}/tags/import`, payload, {
      params,
      headers: { 'Content-Type': isJson ? 'application/json' : 'text/csv; charset=utf-8' }
    })
    .then((r: any) => r.data as ImportTagsResult)
}

export async function downloadExportTags(groupId: string, format: 'csv' | 'json' = 'csv') {
  const resp = await http.get(`/groups/${encodeURIComponent(groupId)}/tags/export`, {
    params: { format },
    responseType: 'blob'
  })
  const blob = resp.data instanceof Blob ? resp.data : new Blob([resp.data])
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `tags-${groupId}.${format}`
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(url)
}

export interface GatewayConfigBundle {
  version: string
  exportedAt?: string
  connections: Connection[]
  northApps: NorthApp[]
  groups: Group[]
  bindings: GroupNorthAppBinding[]
  tags: Tag[]
  templates: DeviceTemplate[]
  rules: EdgeRule[]
}

export function exportGatewayConfig() {
  return http.get('/config/export').then((r: any) => r.data as GatewayConfigBundle)
}

export interface ConfigDiffSection {
  add: string[]
  update: string[]
  remove: string[]
}

export interface ConfigImportDryRunResult {
  dryRun: boolean
  mode: 'merge' | 'replace'
  diff: Record<string, ConfigDiffSection>
}

export function importGatewayConfig(
  bundle: GatewayConfigBundle,
  mode: 'merge' | 'replace' = 'merge',
  options?: { dryRun?: boolean }
) {
  const params: Record<string, any> = { mode }
  if (options?.dryRun) params.dryRun = 'true'
  return http.post('/config/import', bundle, { params }).then((r: any) => r.data)
}

export async function downloadDiagnosticBundle() {
  const resp = await http.get('/diagnostics/bundle', { responseType: 'blob' })
  const blob = resp.data instanceof Blob ? resp.data : new Blob([resp.data], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `jetlinks-edge-diagnostics-${new Date().toISOString().slice(0, 10)}.json`
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(url)
}

export interface StorageBackupInfo {
  name: string
  sizeBytes: number
  createdAt: string
}

export interface StorageBackupStatus {
  supported: boolean
  driver: string
  backupIntervalSec: number
  maxKeep: number
  createdTotal: number
  lastBackupAt?: string
}

export interface StorageRestoreResponse {
  restoredFrom: string
  preRestoreBackup: string
  tablesRestored: number
}

export function listStorageBackups() {
  return http
    .get('/storage/backups')
    .then((r: any) => r.data as { supported: boolean; driver: string; status?: StorageBackupStatus; items: StorageBackupInfo[] })
}

export function createStorageBackup() {
  return http.post('/storage/backups').then((r: any) => r.data as StorageBackupInfo)
}

export function uploadStorageBackup(file: File) {
  const form = new FormData()
  form.append('file', file)
  return http.post('/storage/backups/upload', form, {
    headers: { 'Content-Type': 'multipart/form-data' }
  }).then((r: any) => r.data as StorageBackupInfo)
}

export function restoreStorageBackup(name: string) {
  return http.post(`/storage/backups/${encodeURIComponent(name)}/restore`).then((r: any) => r.data as StorageRestoreResponse)
}

export async function downloadStorageBackup(name: string) {
  const resp = await http.get(`/storage/backups/${encodeURIComponent(name)}`, { responseType: 'blob' })
  const blob = resp.data instanceof Blob ? resp.data : new Blob([resp.data], { type: 'application/octet-stream' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = name
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(url)
}

export function deleteStorageBackup(name: string) {
  return http.delete(`/storage/backups/${encodeURIComponent(name)}`).then((r: any) => r.data)
}

export interface AlarmRecord {
  id: string
  dedupeKey: string
  sourceType: string
  sourceId: string
  sourceName: string
  ruleId?: string
  severity: 'critical' | 'warning' | 'info' | string
  status: 'active' | 'acknowledged' | 'resolved' | string
  message: string
  details?: Record<string, any>
  count: number
  firstSeenAt: string
  lastSeenAt: string
  ackedAt?: string
  ackedBy?: string
  resolvedAt?: string
}

export interface AlarmListResponse {
  items: AlarmRecord[]
  total: number
}

export function listAlarms(params?: {
  status?: string
  severity?: string
  sourceType?: string
  limit?: number
  offset?: number
}) {
  return http.get('/alarms', { params }).then((r: any) => r.data as AlarmListResponse)
}

export function ackAlarm(id: string) {
  return http.post(`/alarms/${encodeURIComponent(id)}/ack`).then((r: any) => r.data as AlarmRecord)
}

export function resolveAlarm(id: string) {
  return http.post(`/alarms/${encodeURIComponent(id)}/resolve`).then((r: any) => r.data as AlarmRecord)
}

export interface RuleCondition {
  tagName: string
  operator: 'gt' | 'gte' | 'lt' | 'lte' | 'eq' | 'neq' | 'between' | 'outside' | 'contains' | 'changed' | 'delta_gt' | 'bad_quality' | string
  threshold?: any
}

export interface RuleAction {
  type: 'raise_alarm' | 'write_tag' | 'emit_event' | 'log' | string
  severity?: 'critical' | 'warning' | 'info' | string
  eventId?: string
  message?: string
  targetGroupId?: string
  targetTagId?: string
  targetTagName?: string
  value?: any
}

export interface EdgeRule {
  id: string
  name: string
  description?: string
  enabled: boolean
  groupId?: string
  conditions: RuleCondition[]
  logic: 'and' | 'or' | string
  durationMs: number
  cooldownMs: number
  actions: RuleAction[]
  createdAt?: string
  updatedAt?: string
}

export interface ConditionEvalResult {
  tagName: string
  operator: string
  threshold?: any
  actual?: any
  quality?: string
  matched: boolean
}

export interface RuleTestResult {
  ruleId: string
  matched: boolean
  unknown?: boolean
  conditions: ConditionEvalResult[]
}

export interface RuleRuntimeSnapshot {
  ruleId: string
  groupId: string
  pendingSince?: string
  lastFired?: string
  activeAlarm: boolean
  triggerCount: number
}

export function listRules() {
  return http.get('/rules').then((r: any) => (r.data.items || []) as EdgeRule[])
}

export function listRuleRuntimes() {
  return http.get('/rules/runtime').then((r: any) => r.data as { items: RuleRuntimeSnapshot[]; triggeredTotal: number })
}

export function getRule(id: string) {
  return http.get(`/rules/${encodeURIComponent(id)}`).then((r: any) => r.data as EdgeRule)
}

export function createRule(data: Partial<EdgeRule>) {
  return http.post('/rules', data).then((r: any) => r.data as EdgeRule)
}

export function updateRule(id: string, data: Partial<EdgeRule>) {
  return http.put(`/rules/${encodeURIComponent(id)}`, data).then((r: any) => r.data as EdgeRule)
}

export function deleteRule(id: string) {
  return http.delete(`/rules/${encodeURIComponent(id)}`).then((r: any) => r.data)
}

export function testRule(
  id: string,
  data?: { groupId?: string; values?: Record<string, any>; prevValues?: Record<string, any> }
) {
  return http.post(`/rules/${encodeURIComponent(id)}/test`, data || {}).then((r: any) => r.data as RuleTestResult)
}

export interface PacketFrame {
  id: number
  timestamp: string
  connectionId: string
  direction: 'tx' | 'rx' | string
  hex: string
  len: number
  note?: string
}

export interface ConnectionTraceState {
  connectionId: string
  enabled: boolean
  capacity: number
  frames: PacketFrame[]
}

export function getConnectionTrace(id: string) {
  return http.get(`/connections/${encodeURIComponent(id)}/trace`).then((r: any) => r.data as ConnectionTraceState)
}

export function toggleConnectionTrace(id: string, enabled: boolean) {
  return http
    .post(`/connections/${encodeURIComponent(id)}/trace`, { enabled })
    .then((r: any) => r.data as { connectionId: string; enabled: boolean })
}

export function clearConnectionTrace(id: string) {
  return http
    .delete(`/connections/${encodeURIComponent(id)}/trace`)
    .then((r: any) => r.data as { connectionId: string; cleared: boolean })
}

export interface BrowseNode {
  id: string
  name: string
  folder: boolean
  type?: string
  accessModes?: string[]
  configuration?: Record<string, any>
}

export function browseConnectionNodes(id: string, nodeId = '') {
  return http
    .get(`/connections/${encodeURIComponent(id)}/browse`, { params: nodeId ? { nodeId } : undefined })
    .then((r: any) => (r.data.items || []) as BrowseNode[])
}

export interface SampleBatchValue {
  tagId: string
  name: string
  value: any
  raw?: any
  quality: string
  error?: string
  time: string
}

export interface SampleBatch {
  groupId: string
  connectionId: string
  driver: string
  groupName: string
  values: SampleBatchValue[]
  timestamp: string
}

export function issueStreamTicket() {
  return http.post('/stream/ticket').then((r: any) => r.data as { ticket: string; expiresIn: number })
}

export async function openValueStream(groupId?: string): Promise<EventSource> {
  const { ticket } = await issueStreamTicket()
  const params = new URLSearchParams({ ticket })
  if (groupId) params.set('groupId', groupId)
  return new EventSource(`/api/v1/stream/values?${params.toString()}`)
}

export function fetchMetricsText() {
  return http.get('/metrics', { baseURL: '', responseType: 'text' }).then((r: any) => r.data as string)
}
