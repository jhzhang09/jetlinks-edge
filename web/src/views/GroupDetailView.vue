<script setup lang="ts">
import { onMounted, onUnmounted, ref, h, computed, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton, NForm, NFormItem, NInput, NInputNumber, NModal, NSelect, NSpace, NSpin, NSwitch, useMessage, useDialog } from 'naive-ui'
import {
  getGroup,
  listTags,
  listDriverExtensions,
  createTag,
  updateTag,
  deleteTag,
  batchTags,
  readTag,
  lastValues,
  configDefaults,
  browseOPCUA,
  openValueStream,
  importTags,
  downloadExportTags,
  saveGroupAsTemplate,
  testConnection,
  listHistory,
  downloadExportHistory,
  listNorthApps,
  type ExtensionDescriptor,
  type Group,
  type Tag,
  type TagWriteResponse,
  type ImportTagsResult,
  type SampleBatch,
  type HistorySample,
  type HistoryQuery
} from '@/api'
import { useI18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import { formatGoDateTime, formatGoTime } from '@/utils/time'
import { apiErrorMessage } from '@/utils/error'
import DynamicConfigForm from '@/components/DynamicConfigForm.vue'
import HistoryTrendChart from '@/components/HistoryTrendChart.vue'
import TagWriteModal from '@/components/TagWriteModal.vue'

const { t } = useI18n()
const auth = useAuthStore()
const route = useRoute(); const router = useRouter(); const msg = useMessage(); const dialog = useDialog()
const groupId = computed(() => route.params.id as string)
const group = ref<Group | null>(null)
const tags = ref<Tag[]>([])
const extensions = ref<ExtensionDescriptor[]>([])
const liveValues = ref<Record<string, any>>({})
const sseState = ref<'live' | 'connecting' | 'off'>('connecting')
let timer: number | null = null
let sseSource: EventSource | null = null
let sseRetry: number | null = null
let sseStopped = false
let sseGen = 0

function clearSseRetry() {
  if (sseRetry != null) {
    window.clearTimeout(sseRetry)
    sseRetry = null
  }
}

function scheduleSseRetry() {
  if (sseStopped) return
  clearSseRetry()
  sseRetry = window.setTimeout(() => { void startValueStream() }, 2000)
}

function closeEventSource(es: EventSource | null) {
  if (!es) return
  es.onerror = null
  es.close()
}

const TYPES = ['bool','int16','uint16','int32','uint32','int64','uint64','float32','float64','string','bytes']
const showCreate = ref(false)
const editing = ref<Partial<Tag> | null>(null)
const form = ref<Partial<Tag>>({ name:'', type:'int16', access:'ro', decimal:1, bias:0, precision:0, deadband:0, reportOnChange:false, minReportIntervalMs:0, config:{} })
const createValueMapText = ref('')
const editValueMapText = ref('')

// 批量导入与模板另存
const showImport = ref(false)
const importContent = ref('')
const importFile = ref<File | null>(null)
const importLoading = ref(false)
const importResult = ref<ImportTagsResult | null>(null)

const showSaveTpl = ref(false)
const saveTplLoading = ref(false)
const saveTplForm = ref({ name: '', description: '' })

const showBrowse = ref(false)
const browseLoading = ref(false)
const browseNodes = ref<any[]>([])
const selectedNodes = ref<any[]>([])
const expandedKeys = ref<string[]>([])
const nodeMap = new Map<string, any>()

function findNodeById(nodes: any[], id: string): any {
  for (const node of nodes) {
    if (node.id === id) return node
    if (node.children) {
      const found = findNodeById(node.children, id)
      if (found) return found
    }
  }
  return null
}

async function openBrowse() {
  browseNodes.value = []
  selectedNodes.value = []
  expandedKeys.value = []
  nodeMap.clear()
  showBrowse.value = true
  browseLoading.value = true
  try {
    const res = await browseOPCUA(groupId.value)
    browseNodes.value = (res.items || []).map(item => {
      nodeMap.set(item.id, item)
      return {
        id: item.id,
        name: item.name,
        folder: item.folder,
        type: item.type,
        children: item.folder ? [{ id: item.id + '_placeholder', name: 'Loading...', folder: false, placeholder: true }] : undefined
      }
    })
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  } finally {
    browseLoading.value = false
  }
}

async function handleExpand(keys: string[]) {
  expandedKeys.value = keys
  for (const key of keys) {
    const node = findNodeById(browseNodes.value, key)
    if (node && node.folder && node.children && node.children.length === 1 && node.children[0].placeholder) {
      try {
        const res = await browseOPCUA(groupId.value, node.id)
        node.children = (res.items || []).map((item: any) => {
          nodeMap.set(item.id, item)
          return {
            id: item.id,
            name: item.name,
            folder: item.folder,
            type: item.type,
            children: item.folder ? [{ id: item.id + '_placeholder', name: 'Loading...', folder: false, placeholder: true }] : undefined
          }
        })
        browseNodes.value = [...browseNodes.value]
      } catch (err: any) {
        msg.error(apiErrorMessage(err, t('common.load_failed')))
      }
    }
  }
}

function handleSelect(keys: any) {
  selectedNodes.value = keys
}

function inferBrowseAccess(modes?: string[]): 'ro' | 'wo' | 'rw' {
  const normalized = (modes || []).map(m => String(m).toLowerCase())
  const canRead = normalized.some(m => m.includes('read') || m === 'r')
  const canWrite = normalized.some(m => m.includes('write') || m === 'w')
  if (canRead && canWrite) return 'rw'
  if (canWrite) return 'wo'
  return 'ro'
}

async function addSelectedNodes() {
  const variableKeys = selectedNodes.value.filter(key => {
    const item = nodeMap.get(key)
    return item && !item.folder
  })

  if (variableKeys.length === 0) {
    msg.warning(t('tags.opcua_select_required'))
    return
  }

  const upsert: Partial<Tag>[] = []
  for (const key of variableKeys) {
    const item = nodeMap.get(key)
    if (!item) continue

    const exists = tags.value.some(t => t.name === item.name || t.config?.nodeId === item.id)
    if (exists) continue

    upsert.push({
      name: item.name,
      type: item.type,
      access: inferBrowseAccess(item.accessModes),
      decimal: 1,
      precision: 0,
      config: {
        nodeId: item.id
      }
    })
  }

  if (upsert.length === 0) {
    msg.info(t('tags.opcua_batch_success').replace('{count}', '0'))
    showBrowse.value = false
    return
  }

  browseLoading.value = true
  try {
    await batchTags(groupId.value, { upsert })
    msg.success(t('tags.opcua_batch_success').replace('{count}', String(upsert.length)))
    showBrowse.value = false
    refresh()
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.create_failed')))
  } finally {
    browseLoading.value = false
  }
}

const browseCols = computed(() => {
  return [
    {
      type: 'selection',
      disabled(row: any) {
        if (row.folder || row.placeholder) return true
        return tags.value.some(t => t.config?.nodeId === row.id)
      }
    },
    {
      title: t('tags.opcua_node_name'),
      key: 'name',
      render(row: any) {
        if (row.placeholder) {
          return h('span', { style: 'color: var(--dim); font-style: italic;' }, 'Loading...')
        }
        if (row.folder) {
          return h('span', { style: 'color: var(--cyan); font-weight: 600;' }, row.name)
        }
        const alreadyExists = tags.value.some(t => t.config?.nodeId === row.id)
        if (alreadyExists) {
          return h('span', { style: 'color: var(--dim);' }, [
            row.name,
            h('span', { class: 'ops-tag dim', style: 'margin-left:6px' }, t('tags.opcua_added'))
          ])
        }
        return h('span', {}, row.name)
      }
    },
    {
      title: 'Node ID',
      key: 'id',
      render(row: any) {
        if (row.placeholder) return '—'
        return h('code', { class: 'ops-mono', style: 'font-size:11px;color:var(--amber)' }, row.id)
      }
    },
    {
      title: t('tags.opcua_class'),
      key: 'folder',
      render(row: any) {
        if (row.placeholder) return '—'
        return h('span', { class: 'ops-tag ' + (row.folder ? 'cyan' : 'amber') }, row.folder ? 'Folder' : 'Variable')
      }
    },
    {
      title: t('tags.opcua_data_type'),
      key: 'type',
      render(row: any) {
        if (row.placeholder || row.folder) return '—'
        return h('code', {}, row.type)
      }
    }
  ]
})


async function refresh() { group.value = await getGroup(groupId.value); tags.value = (await listTags(groupId.value)).items || [] }
async function loadExtensions() { extensions.value = (await listDriverExtensions()).items || [] }
const tagSchema = computed(() => extensions.value.find(item => item.type === group.value?.driver)?.tagSchema || [])
function openCreate() {
  form.value = { name:'', type:'int16', access:'ro', decimal:1, bias:0, precision:0, deadband:0, reportOnChange:false, minReportIntervalMs:0, config:configDefaults(tagSchema.value) }
  createValueMapText.value = ''
  showCreate.value = true
}
async function refreshValues() { liveValues.value = await lastValues(groupId.value) }

function ensureFallbackPolling() {
  if (timer) return
  timer = window.setInterval(() => {
    if (!document.hidden) void refreshValues()
  }, 3000)
}

function stopFallbackPolling() {
  if (timer) {
    window.clearInterval(timer)
    timer = null
  }
}

async function startValueStream() {
  if (sseStopped) return
  const gen = ++sseGen
  clearSseRetry()
  sseState.value = 'connecting'
  try {
    if (sseSource) {
      const prev = sseSource
      sseSource = null
      closeEventSource(prev)
    }
    const es = await openValueStream(groupId.value)
    if (sseStopped || gen !== sseGen) {
      closeEventSource(es)
      return
    }
    es.onopen = () => {
      if (gen !== sseGen) return
      sseState.value = 'live'
      stopFallbackPolling()
    }
    es.addEventListener('snapshot', (ev: MessageEvent) => {
      try {
        const snap = JSON.parse(ev.data)
        const groupMap = snap?.[groupId.value] || snap
        if (groupMap && typeof groupMap === 'object') {
          liveValues.value = { ...liveValues.value, ...groupMap }
        }
      } catch {}
    })
    es.addEventListener('sample', (ev: MessageEvent) => {
      try {
        const batch = JSON.parse(ev.data) as SampleBatch
        if (batch && Array.isArray(batch.values)) {
          const next = { ...liveValues.value }
          for (const tv of batch.values) {
            next[tv.tagId] = tv
          }
          liveValues.value = next
        }
      } catch {}
    })
    es.onerror = () => {
      if (gen !== sseGen) return
      closeEventSource(es)
      if (sseSource === es) sseSource = null
      sseState.value = 'off'
      ensureFallbackPolling()
      scheduleSseRetry()
    }
    sseSource = es
  } catch {
    if (sseStopped || gen !== sseGen) return
    sseState.value = 'off'
    ensureFallbackPolling()
    scheduleSseRetry()
  }
}

onMounted(() => {
  void refresh()
  void loadExtensions()
  void refreshValues()
  void startValueStream()
})

watch(groupId, () => {
  liveValues.value = {}
  historyRows.value = []
  historyLoaded.value = false
  historyTagId.value = ''
  historyRange.value = '1h'
  historyQuality.value = ''
  historyLimit.value = 200
  commission.value = { conn: '', read: '', north: '' }
  writeModalOpen.value = false
  writeModalTag.value = null
  tagSearch.value = ''
  badTagsOnly.value = false
  stopFallbackPolling()
  void refresh()
  void refreshValues()
  void startValueStream()
})

onUnmounted(() => {
  sseStopped = true
  sseGen++
  clearSseRetry()
  stopFallbackPolling()
  const prev = sseSource
  sseSource = null
  closeEventSource(prev)
})

function validateConfig(config: Record<string, any> | undefined, schema: any[]): boolean {
  const cfg = config || {}
  for (const field of schema) {
    if (field.required) {
      const val = cfg[field.key]
      if (val === undefined || val === null || (typeof val === 'string' && val.trim() === '') || (typeof val === 'number' && isNaN(val))) {
        msg.warning(`${field.label} ${t('gw.required_field')}`)
        return false
      }
    }
  }
  return true
}

function parseValueMap(raw: string): Record<string, string> | undefined | null {
  const trimmed = raw.trim()
  if (!trimmed) return undefined
  try {
    const parsed = JSON.parse(trimmed)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      msg.warning('ValueMap must be a JSON object')
      return null
    }
    const out: Record<string, string> = {}
    for (const [k, v] of Object.entries(parsed)) {
      out[k] = String(v)
    }
    return out
  } catch (err: any) {
    msg.warning(`ValueMap JSON invalid: ${err?.message || ''}`)
    return null
  }
}

async function onCreate() {
  if (!form.value.name || !form.value.type) { msg.warning(t('tags.required')); return false }
  if (!validateConfig(form.value.config, tagSchema.value)) return false
  const vm = parseValueMap(createValueMapText.value)
  if (vm === null) return false
  try {
    await createTag(groupId.value, { ...form.value, valueMap: vm })
    msg.success(t('tags.added')); showCreate.value = false
    await refresh()
    return true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.create_failed')))
    return false
  }
}
function startEdit(tg: Tag) {
  editing.value = {
    ...tg,
    bias: tg.bias ?? 0,
    deadband: tg.deadband ?? 0,
    reportOnChange: tg.reportOnChange ?? false,
    minReportIntervalMs: tg.minReportIntervalMs ?? 0,
    config: { ...(tg.config || {}) }
  }
  editValueMapText.value = tg.valueMap && Object.keys(tg.valueMap).length ? JSON.stringify(tg.valueMap, null, 2) : ''
}
async function saveEdit() {
  if (!editing.value?.id) return false
  if (!validateConfig(editing.value?.config, tagSchema.value)) return false
  const vm = parseValueMap(editValueMapText.value)
  if (vm === null) return false
  try {
    await updateTag(editing.value.id, { ...editing.value, valueMap: vm })
    msg.success(t('tags.updated')); editing.value = null; refresh()
    return true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.save_failed')))
    return false
  }
}
function onDelete(tg: Tag) {
  dialog.warning({
    title: t('gw.action_del'),
    content: t('common.delete_confirm_named').replace('{name}', tg.name),
    positiveText: t('tags.confirm'),
    negativeText: t('tags.cancel'),
    onPositiveClick: async () => {
      try {
        await deleteTag(tg.id)
        msg.success(t('tags.removed'))
        refresh()
      } catch (err: any) {
        msg.error(apiErrorMessage(err, t('common.delete_failed')))
      }
    }
  })
}

function openImportModal() {
  importContent.value = ''
  importFile.value = null
  importResult.value = null
  showImport.value = true
}

function onPickImportFile(ev: Event) {
  const input = ev.target as HTMLInputElement
  const f = input.files?.[0] || null
  importFile.value = f
  if (f) {
    const reader = new FileReader()
    reader.onload = () => {
      importContent.value = String(reader.result || '')
    }
    reader.readAsText(f)
  }
}

async function runImport(dryRun: boolean) {
  const payload = importFile.value && !importContent.value ? importFile.value : importContent.value
  if (!payload || (typeof payload === 'string' && !payload.trim())) {
    msg.warning(t('group.import_content'))
    return
  }
  importLoading.value = true
  try {
    const res = await importTags(groupId.value, payload, { dryRun })
    importResult.value = res
    if (!dryRun) {
      msg.success(t('tags.added') + ` (${res.imported || 0})`)
      showImport.value = false
      await refresh()
    }
  } catch (err: any) {
    const dataErr = err?.response?.data
    if (dataErr && (dataErr.errors || dataErr.total !== undefined)) {
      importResult.value = dataErr as ImportTagsResult
    }
    msg.error(apiErrorMessage(err, t('common.save_failed')))
  } finally {
    importLoading.value = false
  }
}

async function onExportTags(format: 'csv' | 'json') {
  try {
    await downloadExportTags(groupId.value, format)
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  }
}

function openSaveTplModal() {
  saveTplForm.value = {
    name: `${group.value?.name || 'Device'} Template`,
    description: group.value?.description || ''
  }
  showSaveTpl.value = true
}

async function onSaveTplConfirm() {
  saveTplLoading.value = true
  try {
    await saveGroupAsTemplate(groupId.value, {
      name: saveTplForm.value.name,
      description: saveTplForm.value.description
    })
    msg.success(t('tags.saved_template'))
    showSaveTpl.value = false
    return true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.save_failed')))
    return false
  } finally {
    saveTplLoading.value = false
  }
}
async function onRead(id: string) {
  try {
    const r = await readTag(id)
    const detail = r.error ? ` ${r.error}` : ''
    msg.info(`${t('tags.val')}: ${JSON.stringify(r.value)} [${r.quality}]${detail}`)
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  }
}

const commission = ref({ conn: '', read: '', north: '' })
const historyRows = ref<HistorySample[]>([])
const historyLoaded = ref(false)
const historyLoading = ref(false)
const historyExporting = ref(false)
const historyTagId = ref('')
const historyRange = ref<'15m' | '1h' | '6h' | '24h' | 'all'>('1h')
const historyQuality = ref('')
const historyLimit = ref(200)

const historyTagOptions = computed(() => [
  { label: t('history.all_tags'), value: '' },
  ...tags.value.map(item => ({ label: item.name, value: item.id }))
])

const historyRangeOptions = computed(() => [
  { label: t('history.range_15m'), value: '15m' },
  { label: t('history.range_1h'), value: '1h' },
  { label: t('history.range_6h'), value: '6h' },
  { label: t('history.range_24h'), value: '24h' },
  { label: t('history.range_all'), value: 'all' }
])

const historyQualityOptions = computed(() => [
  { label: t('history.quality_all'), value: '' },
  { label: t('tags.quality_good'), value: 'good' },
  { label: t('tags.quality_bad'), value: 'bad' }
])

const historyLimitOptions = [
  { label: '200', value: 200 },
  { label: '500', value: 500 },
  { label: '1000', value: 1000 }
]

const showHistoryTrend = computed(() => {
  if (!historyRows.value.length) return false
  if (historyTagId.value) return true
  const uniqueTags = new Set(historyRows.value.map(item => item.tagId || item.name))
  return uniqueTags.size === 1
})

const historyCols = computed(() => [
  { title: t('tags.tag_name'), key: 'name', width: 160, render: (row: HistorySample) => h('span', { style: 'color:var(--cyan);font-weight:600;font-size:12px' }, row.name) },
  { title: t('tags.val'), key: 'value', minWidth: 140, render: (row: HistorySample) => h('code', { class: 'ops-mono' }, JSON.stringify(row.value)) },
  {
    title: t('tags.quality'),
    key: 'quality',
    width: 220,
    render: (row: HistorySample) => {
      const children: any[] = [h('span', { class: `ops-state ${row.quality === 'good' ? 'live' : 'err'}` }, qTag(row.quality))]
      if (row.error) children.push(h('div', { class: 'ops-live-error', title: row.error }, row.error))
      return h('div', { class: 'ops-live-cell' }, children)
    }
  },
  {
    title: t('tags.col_update_time'),
    key: 'sampledAt',
    width: 190,
    render: (row: HistorySample) => h('code', { class: 'ops-mono', style: 'color:var(--muted);font-size:11px;' }, formatGoDateTime(row.sampledAt))
  }
])

function buildHistoryQuery(limitOverride?: number): HistoryQuery {
  const query: HistoryQuery = {
    limit: limitOverride ?? historyLimit.value
  }
  if (historyTagId.value) query.tagId = historyTagId.value
  if (historyQuality.value) query.quality = historyQuality.value
  const rangeMs: Record<string, number> = {
    '15m': 15 * 60 * 1000,
    '1h': 60 * 60 * 1000,
    '6h': 6 * 60 * 60 * 1000,
    '24h': 24 * 60 * 60 * 1000
  }
  const span = rangeMs[historyRange.value]
  if (span) query.from = new Date(Date.now() - span).toISOString()
  return query
}

function openTrace() {
  const connectionId = group.value?.connectionId
  if (!connectionId) return
  void router.push({ path: '/connections', query: { trace: connectionId } })
}

async function stepTestConnection() {
  const connectionId = group.value?.connectionId
  if (!connectionId) {
    commission.value.conn = t('common.load_failed')
    return
  }
  try {
    const result = await testConnection({ id: connectionId })
    commission.value.conn = result.connected
      ? `${t('commission.connected')} ${result.latencyMs}ms`
      : `${t('commission.disconnected')} ${result.error || ''}`
  } catch (err: any) {
    commission.value.conn = apiErrorMessage(err, t('common.load_failed'))
  }
}

async function stepReadOne() {
  const tag = tags.value.find(item => item.access === 'ro' || item.access === 'rw')
  if (!tag) {
    commission.value.read = t('commission.no_tag')
    return
  }
  try {
    const result = await readTag(tag.id)
    const detail = result.error ? ` ${result.error}` : ''
    commission.value.read = `${tag.name}=${JSON.stringify(result.value)} [${result.quality}]${detail}`
  } catch (err: any) {
    commission.value.read = apiErrorMessage(err, t('common.load_failed'))
  }
}

async function stepNorth() {
  const bound = new Set<string>()
  for (const binding of group.value?.bindings || []) {
    if (binding.northAppId) bound.add(binding.northAppId)
  }
  if (group.value?.northAppId) {
    for (const id of group.value.northAppId.split(',')) {
      if (id.trim()) bound.add(id.trim())
    }
  }
  if (!bound.size) {
    commission.value.north = t('commission.no_north')
    return
  }
  try {
    const apps = await listNorthApps()
    const lines = (apps.items || [])
      .filter(app => bound.has(app.id))
      .map(app => `${app.name}: ${app.connected ? t('commission.connected') : t('commission.disconnected')}${app.lastError ? ' ' + app.lastError : ''}`)
    commission.value.north = lines.join('；') || t('commission.no_north')
  } catch (err: any) {
    commission.value.north = apiErrorMessage(err, t('common.load_failed'))
  }
}

async function loadHistory() {
  historyLoading.value = true
  try {
    const result = await listHistory(groupId.value, buildHistoryQuery())
    historyRows.value = result.items || []
    historyLoaded.value = true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  } finally {
    historyLoading.value = false
  }
}

async function onExportHistory(format: 'csv' | 'json') {
  historyExporting.value = true
  try {
    await downloadExportHistory(groupId.value, buildHistoryQuery(2000), format)
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  } finally {
    historyExporting.value = false
  }
}
const writeModalOpen = ref(false)
const writeModalTag = ref<Tag | null>(null)
function openWriteModal(tg: Tag) {
  writeModalTag.value = tg
  writeModalOpen.value = true
}
function onTagWritten(res: TagWriteResponse) {
  if (!res.readBack) return
  liveValues.value[res.readBack.tagId] = {
    value: res.readBack.value,
    quality: res.readBack.quality,
    error: res.readBack.error,
    time: res.readBack.time
  }
}
const qTag = (q: string) => t(q === 'good' ? 'tags.quality_good' : 'tags.quality_bad')
const tagSearch = ref('')
const badTagsOnly = ref(false)
const filteredTags = computed(() => {
  const q = tagSearch.value.trim().toLowerCase()
  return tags.value.filter(item => {
    if (badTagsOnly.value) {
      const v = liveValues.value[item.id]
      if (!v || v.quality === 'good') return false
    }
    if (!q) return true
    const addr = String(item.address || item.config?.nodeId || '').toLowerCase()
    return item.name.toLowerCase().includes(q) || addr.includes(q) || String(item.type || '').toLowerCase().includes(q)
  })
})
const readableCount = computed(() => tags.value.filter(item => item.access === 'ro' || item.access === 'rw').length)
const writableCount = computed(() => tags.value.filter(item => item.access === 'wo' || item.access === 'rw').length)
const liveValueCount = computed(() => Object.keys(liveValues.value).length)
function getSubtitle() {
  if (group.value?.driver === 'opc-ua') {
    return t('tags.opcua_title')
  }
  return t('tags.subtitle')
}

const cols = computed(() => {
  const isOpcUA = group.value?.driver === 'opc-ua'

  const baseCols = [
    { title: t('tags.tag_name'), key: 'name', width: 140, render: (tg: Tag) => h('span', { style: 'color:var(--cyan);font-weight:600;font-size:12px' }, tg.name) },
    {
      title: isOpcUA ? 'Node ID' : t('tags.col_addr'),
      key: 'address',
      width: isOpcUA ? 220 : 100,
      render: (tg: Tag) => h('code', { class: 'ops-mono', style: 'color:var(--amber);font-size:11px' }, isOpcUA ? (tg.config?.nodeId || '—') : tg.address)
    },
    { title: t('tags.col_type'), key: 'type', width: 80, render: (tg: Tag) => h('code', {}, tg.type) },
  ]

  if (!isOpcUA) {
    baseCols.push({ title: t('tags.col_order'), key: 'byteOrder', width: 70, render: (tg: Tag) => h('code', {}, tg.byteOrder) })
  }

  baseCols.push(
    {
      title: t('tags.col_live'),
      key: 'live',
      width: 280,
      render: (tg: Tag) => {
        const v = liveValues.value[tg.id]
        if (!v) return h('span', { style: 'color:var(--dim)' }, '—')
        const cls = v.quality === 'good' ? 'ops-state live' : 'ops-state err'
        const children: any[] = [h('span', { class: cls }, `${JSON.stringify(v.value)}  ${qTag(v.quality)}`)]
        if (v.error) {
          children.push(h('div', { class: 'ops-live-error', title: v.error }, v.error))
        }
        if (v.quality !== 'good' && group.value?.connectionId) {
          children.push(h(NButton, { text: true, size: 'tiny', type: 'error', onClick: openTrace }, () => t('tags.open_trace')))
        }
        return h('div', { class: 'ops-live-cell' }, children)
      }
    },
    {
      title: t('tags.col_update_time'),
      key: 'updateTime',
      width: 110,
      render: (tg: Tag) => {
        const v = liveValues.value[tg.id]
        if (!v || !v.time) return h('span', { style: 'color:var(--dim)' }, '—')
        return h('code', { class: 'ops-mono', style: 'color:var(--muted);font-size:11px;' }, formatGoTime(v.time))
      }
    },
    {
      title: t('devices.col_actions'),
      key: 'action',
      width: 260,
      render: (tg: Tag) => {
        const buttons = []
        if (auth.isAdmin) {
          buttons.push(h(NButton, { class: 'ops-mini-button', size: 'small', onClick: () => startEdit(tg) }, () => t('tags.edit')))
        }
        buttons.push(h(NButton, { class: 'ops-mini-button', size: 'small', type: 'info', disabled: tg.access === 'wo', onClick: () => onRead(tg.id) }, () => t('tags.read')))
        if (auth.isAdmin && (tg.access === 'rw' || tg.access === 'wo')) {
          buttons.push(h(NButton, { class: 'ops-mini-button', size: 'small', type: 'warning', onClick: () => openWriteModal(tg) }, () => t('tags.write')))
        }
        if (auth.isAdmin) {
          buttons.push(h(NButton, { class: 'ops-mini-button', size: 'small', type: 'error', onClick: () => onDelete(tg) }, () => t('tags.del')))
        }
        return h(NSpace, { size: 6, wrap: false, align: 'center' }, () => buttons)
      }
    }
  )

  return baseCols
})
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <div class="group-title-row">
          <button class="ops-button" type="button" @click="router.push('/groups')">{{ t('tags.back_groups') }}</button>
          <h1 class="ops-title">{{ group?.name || '—' }}</h1>
        </div>
        <p class="ops-subtitle">
          {{ getSubtitle() }}
          <span class="ops-sse-pill" :class="sseState" style="margin-left: 10px;" @click="startValueStream()">
            {{ sseState === 'live' ? t('group.sse_live') : sseState === 'connecting' ? t('group.sse_connecting') : t('group.sse_off') }}
          </span>
        </p>
      </div>
      <div class="ops-actions">
        <button v-if="group?.connectionId" class="ops-button" @click="openTrace">{{ t('tags.open_trace') }}</button>
        <button v-if="auth.isAdmin && extensions.find(e => e.type === group?.driver)?.capabilities?.includes('browse')" class="ops-button primary" @click="openBrowse">{{ t('tags.opcua_browse') }}</button>
        <button v-if="auth.isAdmin" class="ops-button primary" @click="openCreate">{{ t('tags.add') }}</button>
        <button v-if="auth.isAdmin" class="ops-button" @click="openImportModal">{{ t('group.import_tags') }}</button>
        <button class="ops-button" @click="onExportTags('csv')">{{ t('group.export_csv') }}</button>
        <button class="ops-button" @click="onExportTags('json')">{{ t('group.export_json') }}</button>
        <button v-if="auth.isAdmin" class="ops-button" @click="openSaveTplModal">{{ t('group.save_template') }}</button>
        <button class="ops-button" @click="refresh">{{ t('tags.refresh') }}</button>
      </div>
    </div>
    <section class="ops-panel health-panel">
      <div class="health-strip compact">
        <div><span>{{ t('tags.total_count') }}</span><strong>{{ tags.length }}</strong><small>{{ group?.driver || '—' }} · {{ group?.mode || 'poll' }}</small></div>
        <div><span>{{ t('tags.readable') }}</span><strong>{{ readableCount }}</strong><small>{{ t('tags.live_polling') }} {{ liveValueCount }}</small></div>
        <div><span>{{ t('tags.writable') }}</span><strong>{{ writableCount }}</strong><small>{{ t('tags.write_support') }}</small></div>
        <div><span>{{ t('tags.plugin_fields') }}</span><strong>{{ tagSchema.length }}</strong><small>{{ t('tags.dynamic_render') }}</small></div>
      </div>
    </section>
    <section class="ops-panel commission-panel">
      <header class="ops-panel-header">
        <h2 class="ops-panel-title">{{ t('commission.title') }}</h2>
      </header>
      <div class="ops-panel-body commission-steps">
        <div v-if="auth.isAdmin">
          <button class="ops-button" @click="stepTestConnection">{{ t('commission.step_conn') }}</button>
          <span>{{ commission.conn || '—' }}</span>
        </div>
        <div>
          <button class="ops-button" @click="stepReadOne">{{ t('commission.step_read') }}</button>
          <span>{{ commission.read || '—' }}</span>
        </div>
        <div>
          <button class="ops-button" @click="stepNorth">{{ t('commission.step_north') }}</button>
          <span>{{ commission.north || '—' }}</span>
        </div>
      </div>
    </section>
    <div class="ops-panel ops-filter-bar">
      <input v-model="tagSearch" class="ops-native-field tag-search" type="text" :placeholder="t('tags.search_placeholder')" />
      <label class="tag-bad-toggle">
        <n-switch v-model:value="badTagsOnly" size="small" />
        <span>{{ t('tags.filter_bad') }}</span>
      </label>
      <span class="ops-panel-meta">{{ filteredTags.length }} / {{ tags.length }}</span>
    </div>
    <div class="ops-table-card">
      <n-data-table :columns="cols" :data="filteredTags" :bordered="false" :pagination="filteredTags.length > 30 ? { pageSize: 30 } : false" size="small" :scroll-x="1200" />
    </div>
    <section class="ops-panel history-panel">
      <header class="ops-panel-header">
        <h2 class="ops-panel-title">{{ t('history.title') }}</h2>
        <div class="history-actions">
          <button class="ops-button" :disabled="historyExporting" @click="onExportHistory('csv')">{{ t('history.export_csv') }}</button>
          <button class="ops-button" :disabled="historyExporting" @click="onExportHistory('json')">{{ t('history.export_json') }}</button>
          <button class="ops-button primary" :disabled="historyLoading" @click="loadHistory">{{ t('history.query') }}</button>
        </div>
      </header>
      <div class="ops-panel-body">
        <p class="ops-subtitle history-hint">{{ t('history.hint') }}</p>
        <div class="history-filter-bar">
          <n-select v-model:value="historyTagId" :options="historyTagOptions" size="small" :placeholder="t('history.filter_tag')" style="width: 190px;" filterable />
          <n-select v-model:value="historyRange" :options="historyRangeOptions" size="small" :placeholder="t('history.filter_range')" style="width: 140px;" />
          <n-select v-model:value="historyQuality" :options="historyQualityOptions" size="small" :placeholder="t('history.filter_quality')" style="width: 130px;" />
          <n-select v-model:value="historyLimit" :options="historyLimitOptions" size="small" :placeholder="t('history.filter_limit')" style="width: 100px;" />
          <span v-if="historyLoaded" class="ops-panel-meta">{{ t('common.items_total').replace('{count}', String(historyRows.length)) }}</span>
        </div>
        <HistoryTrendChart v-if="showHistoryTrend" :samples="historyRows" />
        <p v-else-if="historyRows.length" class="history-trend-note">{{ t('history.trend_hint_select') }}</p>
        <n-spin :show="historyLoading">
          <div v-if="historyRows.length" class="ops-table-card">
            <n-data-table
              :columns="historyCols"
              :data="historyRows"
              :bordered="false"
              :pagination="historyRows.length > 20 ? { pageSize: 20 } : false"
              size="small"
              :scroll-x="720"
            />
          </div>
          <div v-else-if="historyLoaded" class="small-empty">{{ t('history.empty') }}</div>
        </n-spin>
      </div>
    </section>

    <n-modal v-model:show="showCreate" class="ops-dialog ops-dialog-wide" preset="dialog" :title="t('tags.add_title')" :positive-text="t('tags.add_btn')" :negative-text="t('tags.cancel')" @positive-click="onCreate">
      <n-form :model="form" label-placement="top" size="small">
        <div class="ops-form-section">
          <h3 class="ops-form-section-title">{{ t('tags.section_basic') }}</h3>
          <div class="ops-form-grid">
            <n-form-item :label="t('tags.tag_name')" :required="true"><n-input v-model:value="form.name" /></n-form-item>
            <n-form-item :label="t('tags.type')" :required="true"><n-select v-model:value="form.type" :options="TYPES.map(x=>({label:x,value:x}))" /></n-form-item>
            <n-form-item :label="t('tags.access')"><n-select v-model:value="form.access" :options="['ro','rw','wo'].map(a=>({label:a,value:a}))" /></n-form-item>
            <n-form-item :label="t('tags.desc')"><n-input v-model:value="form.description" /></n-form-item>
          </div>
        </div>
        <div class="ops-form-section">
          <h3 class="ops-form-section-title">{{ t('tags.section_pipeline') }}</h3>
          <div class="ops-form-grid">
            <n-form-item :label="t('tags.decimal')"><n-input-number v-model:value="form.decimal" :step="0.1" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tag.bias')"><n-input-number v-model:value="form.bias" :step="0.1" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tags.precision')"><n-input-number v-model:value="form.precision" :min="0" :max="12" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tag.deadband')"><n-input-number v-model:value="form.deadband" :min="0" :step="0.1" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tag.report_on_change')"><n-switch v-model:value="form.reportOnChange" /></n-form-item>
            <n-form-item :label="t('tag.min_report_ms')"><n-input-number v-model:value="form.minReportIntervalMs" :min="0" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tags.write_min')"><n-input-number v-model:value="form.writeMin" clearable style="width:100%" /></n-form-item>
            <n-form-item :label="t('tags.write_max')"><n-input-number v-model:value="form.writeMax" clearable style="width:100%" /></n-form-item>
            <n-form-item class="full" :label="t('tag.value_map')"><n-input v-model:value="createValueMapText" type="textarea" :rows="2" placeholder='{"1":"ON","0":"OFF"}' /></n-form-item>
          </div>
        </div>
        <div v-if="tagSchema.length" class="ops-form-section">
          <h3 class="ops-form-section-title">{{ t('tags.section_driver') }}</h3>
          <div class="ops-form-grid">
            <dynamic-config-form v-model="form.config!" :schema="tagSchema" />
          </div>
        </div>
      </n-form>
    </n-modal>

    <n-modal :show="!!editing" class="ops-dialog ops-dialog-wide" @update:show="(v:boolean)=>{if(!v) editing=null}" preset="dialog" :title="t('tags.edit_title')" :positive-text="t('tags.save')" :negative-text="t('tags.cancel')" @positive-click="saveEdit">
      <n-form v-if="editing" :model="editing" label-placement="top" size="small">
        <div class="ops-form-section">
          <h3 class="ops-form-section-title">{{ t('tags.section_basic') }}</h3>
          <div class="ops-form-grid">
            <n-form-item :label="t('tags.tag_name')" :required="true"><n-input v-model:value="editing!.name" /></n-form-item>
            <n-form-item :label="t('tags.type')" :required="true"><n-select v-model:value="editing!.type" :options="TYPES.map(x=>({label:x,value:x}))" /></n-form-item>
            <n-form-item :label="t('tags.access')"><n-select v-model:value="editing!.access" :options="['ro','rw','wo'].map(a=>({label:a,value:a}))" /></n-form-item>
            <n-form-item :label="t('tags.desc')"><n-input v-model:value="editing!.description" /></n-form-item>
          </div>
        </div>
        <div class="ops-form-section">
          <h3 class="ops-form-section-title">{{ t('tags.section_pipeline') }}</h3>
          <div class="ops-form-grid">
            <n-form-item :label="t('tags.decimal')"><n-input-number v-model:value="editing!.decimal" :step="0.1" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tag.bias')"><n-input-number v-model:value="editing!.bias" :step="0.1" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tags.precision')"><n-input-number v-model:value="editing!.precision" :min="0" :max="12" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tag.deadband')"><n-input-number v-model:value="editing!.deadband" :min="0" :step="0.1" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tag.report_on_change')"><n-switch v-model:value="editing!.reportOnChange" /></n-form-item>
            <n-form-item :label="t('tag.min_report_ms')"><n-input-number v-model:value="editing!.minReportIntervalMs" :min="0" style="width:100%" /></n-form-item>
            <n-form-item :label="t('tags.write_min')"><n-input-number v-model:value="editing!.writeMin" clearable style="width:100%" /></n-form-item>
            <n-form-item :label="t('tags.write_max')"><n-input-number v-model:value="editing!.writeMax" clearable style="width:100%" /></n-form-item>
            <n-form-item class="full" :label="t('tag.value_map')"><n-input v-model:value="editValueMapText" type="textarea" :rows="2" placeholder='{"1":"ON","0":"OFF"}' /></n-form-item>
          </div>
        </div>
        <div v-if="tagSchema.length" class="ops-form-section">
          <h3 class="ops-form-section-title">{{ t('tags.section_driver') }}</h3>
          <div class="ops-form-grid">
            <dynamic-config-form v-model="editing!.config!" :schema="tagSchema" />
          </div>
        </div>
      </n-form>
    </n-modal>

    <!-- 批量导入点位 -->
    <n-modal v-model:show="showImport" class="ops-dialog ops-dialog-wide" preset="dialog" :title="t('group.import_title')">
      <n-form label-placement="top" size="small">
        <n-form-item :label="t('group.import_content')">
          <div style="width: 100%; display: flex; flex-direction: column; gap: 8px;">
            <input type="file" accept=".csv,.json,text/csv,application/json" @change="onPickImportFile" />
            <n-input v-model:value="importContent" type="textarea" :rows="8" placeholder="name,address,dataType,access,unit,decimal,bias,precision,deadband,reportOnChange,minReportIntervalMs,byteOrder,unitId,bit,length" />
          </div>
        </n-form-item>
      </n-form>
      <div style="display: flex; gap: 8px; margin-bottom: 12px;">
        <n-button size="small" :loading="importLoading" @click="runImport(true)">{{ t('group.import_dry_run') }}</n-button>
        <n-button size="small" type="primary" :loading="importLoading" @click="runImport(false)">{{ t('group.import_commit') }}</n-button>
      </div>
      <div v-if="importResult" class="ops-panel" style="padding: 10px;">
        <div class="ops-mono" style="font-size: 12px; margin-bottom: 6px;">
          {{ t('group.import_summary')
            .replace('{total}', String(importResult.total ?? (importResult.items?.length || 0)))
            .replace('{valid}', String(importResult.validCount ?? (importResult.items?.length || 0)))
            .replace('{invalid}', String(importResult.invalidCount ?? (importResult.errors?.length || 0))) }}
        </div>
        <div v-for="(err, idx) in importResult.errors || []" :key="idx" style="color: var(--red); font-size: 12px; font-family: var(--mono);">
          #{{ err.index }} {{ err.name || '' }}: {{ err.error }}
        </div>
      </div>
    </n-modal>

    <!-- 另存为模板 -->
    <n-modal v-model:show="showSaveTpl" class="ops-dialog" preset="dialog" :title="t('group.save_template')" :positive-text="t('group.save_template')" :negative-text="t('tags.cancel')" :loading="saveTplLoading" @positive-click="onSaveTplConfirm">
      <n-form :model="saveTplForm" label-placement="left" label-width="140" size="small">
        <n-form-item :label="t('tpl.name')" :required="true"><n-input v-model:value="saveTplForm.name" /></n-form-item>
        <n-form-item :label="t('tpl.desc')"><n-input v-model:value="saveTplForm.description" /></n-form-item>
      </n-form>
    </n-modal>

    <!-- 浏览 OPC UA 节点的 Modal -->
    <n-modal v-model:show="showBrowse" class="ops-dialog ops-dialog-wide" preset="dialog" :title="t('tags.opcua_title')">
      <div class="browse-head">
        <span class="ops-modal-note">
          {{ t('tags.opcua_select') }}
        </span>
        <button class="ops-button primary" :disabled="selectedNodes.length === 0 || browseLoading" @click="addSelectedNodes">
          {{ t('tags.opcua_batch_add').replace('{count}', String(selectedNodes.length)) }}
        </button>
      </div>
      <n-spin :show="browseLoading">
        <div class="ops-scroll-box ops-table-card">
          <n-data-table
            :columns="browseCols"
            :data="browseNodes"
            :bordered="true"
            :pagination="false"
            size="small"
            :row-key="(row: any) => row.id"
            :expanded-row-keys="expandedKeys"
            @update:expanded-row-keys="handleExpand"
            @update:checked-row-keys="handleSelect"
          />
        </div>
      </n-spin>
    </n-modal>

    <TagWriteModal
      v-model:show="writeModalOpen"
      :tag="writeModalTag"
      :current-value="writeModalTag ? liveValues[writeModalTag.id]?.value : undefined"
      :current-quality="writeModalTag ? liveValues[writeModalTag.id]?.quality : undefined"
      @written="onTagWritten"
    />
  </div>
</template>

<style scoped>
.group-title-row { display: flex; align-items: center; gap: 10px; }
.health-panel { margin-bottom: 12px; }.health-strip.compact { display: grid; grid-template-columns: repeat(4, 1fr); }.health-strip.compact > div { min-height: 96px; padding: 16px; border-right: 1px solid var(--line); }.health-strip.compact > div:last-child { border-right: 0; }.health-strip span, .health-strip small { display: block; color: var(--muted); font-size: 13px; }.health-strip strong { display: block; margin: 9px 0 8px; color: var(--text-strong); font: 650 28px/1 var(--mono); }.browse-head { margin-bottom: 12px; display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.commission-panel, .history-panel { margin: 12px 0; }
.commission-steps { display: grid; gap: 10px; }
.commission-steps > div { display: flex; gap: 12px; align-items: center; flex-wrap: wrap; }
.commission-steps span { color: var(--muted); font-size: 13px; }
.history-hint { margin: 0 0 10px; }
.history-actions { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.history-filter-bar { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; margin-bottom: 12px; }
.history-trend-note { margin: 0 0 10px; font-size: 12px; color: var(--dim); }
.tag-search { flex: 1 1 220px; max-width: 340px; }
.tag-bad-toggle { display: inline-flex; align-items: center; gap: 8px; color: var(--muted); font-size: 13px; }
.ops-actions { flex-wrap: wrap; }
.small-empty { padding: 16px; color: var(--dim); font-size: 13px; text-align: center; }
@media (max-width: 900px) { .health-strip.compact { grid-template-columns: repeat(2, 1fr); } }
@media (max-width: 620px) { .health-strip.compact { grid-template-columns: 1fr; }.ops-actions, .browse-head { flex-wrap: wrap; } }
</style>
