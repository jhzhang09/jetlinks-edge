<script setup lang="ts">
import { computed, h, onMounted, onUnmounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NButton, NDataTable, NInput, NSelect, NSwitch, useMessage, type DataTableColumns } from 'naive-ui'
import {
  listGroups,
  listTags,
  lastValues,
  openValueStream,
  type Group,
  type Tag,
  type TagWriteResponse,
  type SampleBatch,
  type SampleBatchValue
} from '@/api'
import { useI18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import { formatGoTime } from '@/utils/time'
import { apiErrorMessage } from '@/utils/error'
import TagWriteModal, { type WritableTagTarget } from '@/components/TagWriteModal.vue'

interface MonitorRow {
  key: string
  groupId: string
  connectionId?: string
  groupName: string
  tagId: string
  tagName: string
  address: string
  type: string
  access: 'ro' | 'wo' | 'rw' | string
  valueMap?: Record<string, string>
  writeMin?: number | null
  writeMax?: number | null
  description?: string
  value: any
  raw: any
  quality: string
  error?: string
  time?: string
}

const { t } = useI18n()
const auth = useAuthStore()
const router = useRouter()
const msg = useMessage()

const groups = ref<Group[]>([])
const rowsMap = ref<Record<string, MonitorRow>>({})
const groupFilter = ref<string>('')
const searchQuery = ref('')
const badQualityOnly = ref(false)
const paused = ref(false)
const sseState = ref<'live' | 'connecting' | 'off'>('connecting')

const writeModalOpen = ref(false)
const writeRowKey = ref<string | null>(null)
const writeTagTarget = computed<WritableTagTarget | null>(() => {
  if (!writeRowKey.value) return null
  const r = rowsMap.value[writeRowKey.value]
  if (!r) return null
  return {
    id: r.tagId,
    name: r.tagName,
    address: r.address,
    type: r.type,
    access: r.access,
    valueMap: r.valueMap,
    writeMin: r.writeMin,
    writeMax: r.writeMax,
    description: r.description
  }
})
const writeCurrentRow = computed(() => (writeRowKey.value ? rowsMap.value[writeRowKey.value] : null))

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
  sseRetry = window.setTimeout(() => { void connectStream() }, 2000)
}

function closeEventSource(es: EventSource | null) {
  if (!es) return
  es.onerror = null
  es.close()
}

const groupOptions = computed(() => [
  { label: t('monitor.all_groups'), value: '' },
  ...groups.value.map(g => ({ label: `${g.name} (${g.driver || '--'})`, value: g.id }))
])

function applySampleValue(groupId: string, groupName: string, tv: SampleBatchValue) {
  const key = `${groupId}:${tv.tagId}`
  const existing = rowsMap.value[key]
  rowsMap.value[key] = {
    key,
    groupId,
    connectionId: existing?.connectionId || groups.value.find(item => item.id === groupId)?.connectionId,
    groupName: existing?.groupName || groupName || groupId,
    tagId: tv.tagId,
    tagName: existing?.tagName || tv.name,
    address: existing?.address || '—',
    type: existing?.type || '—',
    access: existing?.access || 'ro',
    valueMap: existing?.valueMap,
    writeMin: existing?.writeMin,
    writeMax: existing?.writeMax,
    description: existing?.description,
    value: tv.value,
    raw: tv.raw,
    quality: tv.quality,
    error: tv.error,
    time: tv.time
  }
}

async function loadMetadataAndSnapshot() {
  try {
    const gr = await listGroups()
    groups.value = gr.items || []
    const nextMap: Record<string, MonitorRow> = {}

    await Promise.all(
      groups.value.map(async (g: Group) => {
        const [tagsRes, vals] = await Promise.all([
          listTags(g.id).catch(() => ({ items: [] as Tag[] })),
          lastValues(g.id).catch(() => ({} as Record<string, SampleBatchValue>))
        ])
        for (const tg of tagsRes.items || []) {
          const valObj = vals?.[tg.id]
          const key = `${g.id}:${tg.id}`
          const addr = g.driver === 'opc-ua' ? (tg.config?.nodeId || tg.address || '—') : (tg.address || String(tg.config?.address ?? '—'))
          nextMap[key] = {
            key,
            groupId: g.id,
            connectionId: g.connectionId,
            groupName: g.name,
            tagId: tg.id,
            tagName: tg.name,
            address: addr,
            type: tg.type,
            access: tg.access,
            valueMap: tg.valueMap,
            writeMin: tg.writeMin,
            writeMax: tg.writeMax,
            description: tg.description,
            value: valObj ? valObj.value : undefined,
            raw: valObj ? valObj.raw : undefined,
            quality: valObj ? valObj.quality : 'uncertain',
            error: valObj?.error,
            time: valObj?.time
          }
        }
      })
    )
    rowsMap.value = nextMap
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  }
}

async function connectStream() {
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
    const es = await openValueStream(groupFilter.value || undefined)
    if (sseStopped || gen !== sseGen) {
      closeEventSource(es)
      return
    }
    es.onopen = () => {
      if (gen !== sseGen) return
      sseState.value = 'live'
    }
    es.addEventListener('snapshot', (ev: MessageEvent) => {
      if (paused.value) return
      try {
        const payload = JSON.parse(ev.data) as Record<string, Record<string, SampleBatchValue>>
        if (!payload || typeof payload !== 'object') return
        for (const [gid, tagMap] of Object.entries(payload)) {
          if (!tagMap || typeof tagMap !== 'object') continue
          const gName = groups.value.find(g => g.id === gid)?.name || gid
          for (const tv of Object.values(tagMap)) {
            applySampleValue(gid, gName, tv)
          }
        }
      } catch {}
    })
    es.addEventListener('sample', (ev: MessageEvent) => {
      if (paused.value) return
      try {
        const batch = JSON.parse(ev.data) as SampleBatch
        if (!batch || !Array.isArray(batch.values)) return
        for (const tv of batch.values) {
          applySampleValue(batch.groupId, batch.groupName, tv)
        }
      } catch {}
    })
    es.onerror = () => {
      if (gen !== sseGen) return
      closeEventSource(es)
      if (sseSource === es) sseSource = null
      sseState.value = 'off'
      scheduleSseRetry()
    }
    sseSource = es
  } catch {
    if (sseStopped || gen !== sseGen) return
    sseState.value = 'off'
    scheduleSseRetry()
  }
}

async function refreshAll() {
  await loadMetadataAndSnapshot()
  await connectStream()
}

onMounted(() => {
  void refreshAll()
})

onUnmounted(() => {
  sseStopped = true
  sseGen++
  clearSseRetry()
  const prev = sseSource
  sseSource = null
  closeEventSource(prev)
})

function openWriteModal(row: MonitorRow) {
  writeRowKey.value = row.key
  writeModalOpen.value = true
}

function onTagWritten(res: TagWriteResponse) {
  if (!res.readBack || !writeRowKey.value) return
  const existing = rowsMap.value[writeRowKey.value]
  if (!existing) return
  rowsMap.value[writeRowKey.value] = {
    ...existing,
    value: res.readBack.value,
    quality: res.readBack.quality,
    error: res.readBack.error,
    time: res.readBack.time
  }
}

const filteredRows = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  return Object.values(rowsMap.value)
    .filter(r => {
      if (groupFilter.value && r.groupId !== groupFilter.value) return false
      if (badQualityOnly.value && r.quality === 'good') return false
      if (!q) return true
      return (
        r.tagName.toLowerCase().includes(q) ||
        r.address.toLowerCase().includes(q) ||
        r.groupName.toLowerCase().includes(q)
      )
    })
    .sort((a, b) => a.groupName.localeCompare(b.groupName) || a.tagName.localeCompare(b.tagName))
})

const goodCount = computed(() => filteredRows.value.filter(r => r.quality === 'good').length)
const badCount = computed(() => filteredRows.value.filter(r => r.quality === 'bad').length)

const columns = computed<DataTableColumns<MonitorRow>>(() => [
  { title: t('monitor.col_group'), key: 'groupName', width: 150, ellipsis: { tooltip: true }, render: r => h('span', { class: 'ops-tag cyan' }, r.groupName) },
  { title: t('monitor.col_tag'), key: 'tagName', width: 150, render: r => h('strong', { style: 'color: var(--text-strong);' }, r.tagName) },
  { title: t('monitor.col_address'), key: 'address', width: 160, ellipsis: { tooltip: true }, render: r => h('code', { class: 'ops-mono', style: 'color: var(--amber); font-size: 12px;' }, r.address) },
  { title: t('tags.col_type'), key: 'type', width: 85, render: r => h('code', {}, r.type) },
  {
    title: t('monitor.col_value'),
    key: 'value',
    minWidth: 150,
    render: r => h('code', { class: 'ops-mono', style: 'color: var(--cyan); font-weight: 600;' }, r.value !== undefined ? JSON.stringify(r.value) : '—')
  },
  {
    title: t('monitor.col_raw'),
    key: 'raw',
    width: 110,
    render: r => h('code', { class: 'ops-mono', style: 'color: var(--muted); font-size: 12px;' }, r.raw !== undefined ? JSON.stringify(r.raw) : '—')
  },
  {
    title: t('monitor.col_quality'),
    key: 'quality',
    width: 220,
    render: r => {
      const cls = r.quality === 'good' ? 'live' : r.quality === 'bad' ? 'err' : 'warn'
      const label = r.quality === 'good' ? t('tags.quality_good') : r.quality === 'bad' ? t('tags.quality_bad') : r.quality
      const children: any[] = [h('span', { class: `ops-state ${cls}` }, label)]
      if (r.error) {
        children.push(h('div', { class: 'ops-live-error', title: r.error }, r.error))
      }
      if (r.quality === 'bad' && r.connectionId) {
        children.push(h(NButton, {
          text: true,
          size: 'tiny',
          type: 'error',
          onClick: () => router.push({ path: '/connections', query: { trace: r.connectionId } })
        }, () => t('tags.open_trace')))
      }
      return h('div', { class: 'ops-live-cell' }, children)
    }
  },
  {
    title: t('monitor.col_time'),
    key: 'time',
    width: 110,
    render: r => h('code', { class: 'ops-mono', style: 'font-size: 11px; color: var(--muted);' }, formatGoTime(r.time))
  },
  ...(auth.isAdmin ? [{
    title: t('dash.col_actions'),
    key: 'action',
    width: 120,
    render: (r: MonitorRow) => {
      if (r.access !== 'rw' && r.access !== 'wo') return h('span', { style: 'color: var(--dim); font-size: 12px;' }, t('write.readonly'))
      return h(NButton, { class: 'ops-mini-button', size: 'small', type: 'warning', onClick: () => openWriteModal(r) }, () => t('monitor.write'))
    }
  }] : [])
])
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <h1 class="ops-title">{{ t('monitor.title') }}</h1>
        <p class="ops-subtitle">
          {{ t('monitor.subtitle') }}
          <span class="ops-sse-pill" :class="sseState" style="margin-left: 10px;" @click="connectStream">
            {{ sseState === 'live' ? t('group.sse_live') : sseState === 'connecting' ? t('group.sse_connecting') : t('group.sse_off') }}
          </span>
        </p>
      </div>
      <div class="ops-actions">
        <button class="ops-button" @click="paused = !paused">{{ t(paused ? 'monitor.resume' : 'monitor.pause') }}</button>
        <button class="ops-button" @click="connectStream">{{ t('monitor.reconnect') }}</button>
        <button class="ops-button primary" @click="refreshAll">{{ t('devices.refresh') }}</button>
      </div>
    </div>

    <section class="ops-panel health-panel">
      <div class="health-strip compact">
        <div><span>{{ t('tags.total_count') }}</span><strong>{{ filteredRows.length }}</strong><small>{{ t('monitor.all_groups') }}: {{ groups.length }}</small></div>
        <div><span>{{ t('tags.quality_good') }}</span><strong style="color: var(--green);">{{ goodCount }}</strong><small>{{ t('tags.quality_good') }}</small></div>
        <div><span>{{ t('tags.quality_bad') }}</span><strong style="color: var(--red);">{{ badCount }}</strong><small>{{ t('tags.quality_bad') }}</small></div>
        <div><span>{{ t('monitor.sse_status') }}</span><strong class="cyan">{{ sseState.toUpperCase() }}</strong><small>{{ t(paused ? 'monitor.paused' : 'monitor.streaming') }}</small></div>
      </div>
    </section>

    <div class="ops-panel" style="padding: 12px 16px; margin-bottom: 12px; display: flex; flex-wrap: wrap; gap: 12px; align-items: center;">
      <n-select v-model:value="groupFilter" :options="groupOptions" size="small" style="width: 240px;" @update:value="connectStream" />
      <n-input v-model:value="searchQuery" size="small" clearable :placeholder="t('monitor.search')" style="width: 260px;" />
      <div style="display: flex; align-items: center; gap: 8px; font-size: 13px; color: var(--muted);">
        <span>{{ t('monitor.quality_only') }}</span>
        <n-switch v-model:value="badQualityOnly" size="small" />
      </div>
    </div>

    <div class="ops-table-card">
      <n-data-table :columns="columns" :data="filteredRows" :bordered="false" :pagination="filteredRows.length > 50 ? { pageSize: 50 } : false" size="small" :scroll-x="1120">
        <template #empty>
          <div class="ops-empty">{{ t('monitor.empty') }}</div>
        </template>
      </n-data-table>
    </div>

    <TagWriteModal
      v-model:show="writeModalOpen"
      :tag="writeTagTarget"
      :current-value="writeCurrentRow?.value"
      :current-quality="writeCurrentRow?.quality"
      @written="onTagWritten"
    />
  </div>
</template>

<style scoped>
.health-panel { margin-bottom: 12px; }
.health-strip.compact { display: grid; grid-template-columns: repeat(4, 1fr); }
.health-strip.compact > div { min-height: 92px; padding: 14px 16px; border-right: 1px solid var(--line); }
.health-strip.compact > div:last-child { border-right: 0; }
.health-strip span, .health-strip small { display: block; color: var(--muted); font-size: 13px; }
.health-strip strong { display: block; margin: 8px 0 6px; color: var(--text-strong); font: 650 26px/1 var(--mono); }
.cyan { color: var(--cyan); }
@media (max-width: 900px) { .health-strip.compact { grid-template-columns: repeat(2, 1fr); } }
</style>
