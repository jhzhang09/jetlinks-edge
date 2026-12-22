<script setup lang="ts">
import { computed, onMounted, ref, h } from 'vue'
import { NSpace, NSpin, useMessage, useDialog, NButton, NInput, NSwitch, NSelect, NTooltip, type DataTableColumns } from 'naive-ui'
import {
  listNorthApps,
  listNorthExtensions,
  createNorthApp,
  updateNorthApp,
  deleteNorthApp,
  reloadNorthApp,
  getNorthAppQueue,
  flushNorthAppQueue,
  clearNorthAppQueue,
  configDefaults,
  type ExtensionDescriptor,
  type NorthApp,
  type NorthAppStatus,
  type NorthQueueItem,
  type NorthQueueSnapshot
} from '@/api'
import { useI18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import { apiErrorMessage } from '@/utils/error'
import { formatGoDateTime } from '@/utils/time'
import DynamicConfigForm from '@/components/DynamicConfigForm.vue'

const { t, pluginDesc } = useI18n()
const auth = useAuthStore()
const msg = useMessage()
const dialog = useDialog()
const apps = ref<NorthAppStatus[]>([])
const types = ref<string[]>([])
const extensions = ref<ExtensionDescriptor[]>([])
const loading = ref(false)

const showForm = ref(false); const editing = ref<Partial<NorthApp> | null>(null)
const form = ref<Partial<NorthApp>>({ name:'', type:'jetlinks-mqtt', enabled:true,
  config: {} })

// 待发队列检查器状态
const showQueue = ref(false)
const queueTarget = ref<NorthAppStatus | null>(null)
const queueSnap = ref<NorthQueueSnapshot | null>(null)
const queueLoading = ref(false)
const queueFlushing = ref(false)
const queueClearing = ref(false)

const schemaFor = (type?: string) => extensions.value.find(item => item.type === type)?.configSchema || []
const extensionOptions = () => extensions.value.map(item => ({ label: t(item.name), value: item.type }))
const descriptorFor = (type?: string) => extensions.value.find(item => item.type === type)
const enabledCount = computed(() => apps.value.filter(item => item.enabled).length)
const connectedCount = computed(() => apps.value.filter(item => item.connected).length)
const runningCount = computed(() => apps.value.filter(item => item.running).length)
function changeType(type: string) {
  form.value.type = type
  form.value.config = configDefaults(schemaFor(type))
}

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}

async function refresh() {
  loading.value = true
  try {
    const [appsResult, extensionResult] = await Promise.all([listNorthApps(), listNorthExtensions()])
    apps.value = appsResult.items || []
    types.value = appsResult.types || []
    extensions.value = extensionResult.items || []
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  } finally { loading.value = false }
}
onMounted(refresh)

function openCreate() {
  editing.value = null
  form.value = { name:'', type:'jetlinks-mqtt', enabled:true,
    config: configDefaults(schemaFor('jetlinks-mqtt')) }
  showForm.value = true
}
async function openEdit(id: string) {
  try {
    const r = await import('@/api'); const detail = await r.getNorthApp(id)
    editing.value = detail
    form.value = { name: detail.name, description: detail.description, type: detail.type, enabled: detail.enabled, config: detail.config || {} }
    showForm.value = true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  }
}

async function loadQueueSnapshot(id: string) {
  queueLoading.value = true
  try {
    queueSnap.value = await getNorthAppQueue(id, 50)
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  } finally {
    queueLoading.value = false
  }
}

async function openQueue(app: NorthAppStatus) {
  queueTarget.value = app
  queueSnap.value = null
  showQueue.value = true
  await loadQueueSnapshot(app.id)
}

async function onFlushQueue() {
  if (!queueTarget.value) return
  if (!queueSnap.value?.running || !queueSnap.value?.connected) {
    msg.warning(t('queue.flush_offline'))
    return
  }
  queueFlushing.value = true
  try {
    const res = await flushNorthAppQueue(queueTarget.value.id)
    msg.success(
      t('queue.flush_ok')
        .replace('{replayed}', String(res.replayed))
        .replace('{remaining}', String(res.remaining))
    )
    await Promise.all([loadQueueSnapshot(queueTarget.value.id), refresh()])
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.save_failed')))
  } finally {
    queueFlushing.value = false
  }
}

function onClearQueue() {
  if (!queueTarget.value) return
  const target = queueTarget.value
  dialog.warning({
    title: t('queue.clear'),
    content: t('queue.clear_confirm').replace('{name}', target.name),
    positiveText: t('tags.confirm'),
    negativeText: t('gw.cancel'),
    onPositiveClick: async () => {
      queueClearing.value = true
      try {
        const res = await clearNorthAppQueue(target.id)
        msg.success(t('queue.clear_ok').replace('{deleted}', String(res.deleted)))
        await Promise.all([loadQueueSnapshot(target.id), refresh()])
      } catch (err: any) {
        msg.error(apiErrorMessage(err, t('common.delete_failed')))
      } finally {
        queueClearing.value = false
      }
    }
  })
}

const queueCols = computed<DataTableColumns<NorthQueueItem>>(() => [
  { title: t('queue.col_id'), key: 'id', width: 72, render: (row) => h('code', { class: 'ops-mono' }, String(row.id)) },
  { title: t('queue.col_group'), key: 'groupId', minWidth: 120, ellipsis: { tooltip: true } },
  { title: t('queue.col_device'), key: 'deviceId', minWidth: 120, ellipsis: { tooltip: true }, render: (row) => row.deviceId || '—' },
  { title: t('queue.col_type'), key: 'type', width: 120, render: (row) => h('span', { class: 'ops-tag cyan' }, row.type || '—') },
  { title: t('queue.col_size'), key: 'sizeBytes', width: 90, render: (row) => h('code', { class: 'ops-mono' }, formatBytes(row.sizeBytes)) },
  { title: t('queue.col_created'), key: 'createdAt', width: 170, render: (row) => h('code', { class: 'ops-mono', style: 'color:var(--muted);font-size:11px;' }, formatGoDateTime(row.createdAt)) },
  { title: t('queue.col_timestamp'), key: 'timestamp', width: 170, render: (row) => h('code', { class: 'ops-mono', style: 'color:var(--muted);font-size:11px;' }, formatGoDateTime(row.timestamp)) }
])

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

async function onSubmit() {
  if (!form.value.name?.trim() || !form.value.type) {
    msg.warning(t('gw.required'))
    return false
  }
  if (!validateConfig(form.value.config, schemaFor(form.value.type))) return false
  try {
    const payload = { ...form.value, name: form.value.name.trim() }
    if (editing.value?.id) {
      await updateNorthApp(editing.value.id, payload)
      msg.success(t('gw.updated'))
    } else {
      await createNorthApp(payload)
      msg.success(t('gw.registered'))
    }
    showForm.value = false
    await refresh()
    return true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.save_failed')))
    return false
  }
}
function onDelete(a: NorthAppStatus) {
  dialog.warning({
    title: t('gw.action_del'),
    content: t('common.delete_confirm_named').replace('{name}', a.name),
    positiveText: t('tags.confirm'),
    negativeText: t('gw.cancel'),
    onPositiveClick: async () => {
      try {
        await deleteNorthApp(a.id)
        msg.success(t('gw.removed'))
        await refresh()
      } catch (err: any) {
        msg.error(apiErrorMessage(err, t('common.delete_failed')))
      }
    }
  })
}
async function onReload(id: string) {
  try {
    await reloadNorthApp(id)
    msg.success(t('gw.reloaded'))
    await refresh()
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.reload_failed')))
  }
}

const cols = computed<DataTableColumns<NorthAppStatus>>(() => [
  { title: t('gw.col_id'), key: 'id', width: 150, render: (a: NorthAppStatus) => h('code', { class:'ops-mono', style: 'color:var(--amber);font-size:11px' }, a.id.slice(0,12)+'…') },
  { title: t('gw.col_name'), key: 'name', minWidth: 160, ellipsis: { tooltip: true }, render: (a: NorthAppStatus) => h('span', { style: 'font-weight:600;color:var(--text-strong);white-space:nowrap;' }, a.name) },
  { title: t('gw.col_type'), key: 'type', width: 220, render: (a: NorthAppStatus) => h('span', { class: 'ops-tag cyan' }, t(descriptorFor(a.type)?.name || a.type)) },
  {
    title: t('gw.col_state'), key: 'running', width: 110,
    render: (a: NorthAppStatus) => {
      if (!a.enabled) return h('span', { class: 'ops-state dead' }, t('state.disabled'))
      if (a.connected) return h('span', { class: 'ops-state live' }, t('gw.state_online'))
      if (a.running && a.lastError) {
        return h(NTooltip, { trigger: 'hover', placement: 'top' }, {
          trigger: () => h('span', { class: 'ops-state err', style: 'cursor: pointer;' }, t('gw.state_err')),
          default: () => a.lastError
        })
      }
      if (a.running) return h('span', { class: 'ops-state warn' }, t('gw.state_starting'))
      return h('span', { class: 'ops-state dead' }, t('gw.state_off'))
    }
  },
  { title: t('gw.col_enabled'), key: 'enabled', width: 80, render: (a: NorthAppStatus) => h('span', { class: 'ops-tag '+(a.enabled?'cyan':'dim') }, t(a.enabled?'gw.enabled_yes':'gw.enabled_no')) },
  {
    title: t('gw.col_queue'),
    key: 'queue',
    width: 110,
    render: (a: NorthAppStatus) => {
      const diskDepth = a.stats?.queueDepth ?? a.stats?.diskQueueDepth ?? 0
      const memDepth = a.stats?.deliveryQueued || 0
      const diskBytes = a.stats?.queueBytes ?? a.stats?.diskQueueBytes ?? 0
      const sent = a.stats?.deliverySucceeded ?? a.stats?.published ?? 0
      const failed = a.stats?.deliveryFailed ?? a.stats?.publishFailed ?? 0
      const replayed = a.stats?.diskReplayed || 0
      const pending = diskDepth + memDepth
      const detail = `disk=${diskDepth} (${formatBytes(diskBytes)}), mem=${memDepth}, delivered=${sent}, replayed=${replayed}, failed=${failed}`
      return h(NTooltip, { trigger: 'hover', placement: 'top' }, {
        trigger: () => h('span', {
          class: `ops-tag ${pending > 0 ? 'amber' : 'dim'}`,
          style: 'cursor: pointer;',
          onClick: () => void openQueue(a)
        }, String(pending)),
        default: () => detail
      })
    }
  },
  { title: t('gw.col_actions'), key: 'action', width: 260,
    render: (a: NorthAppStatus) => {
      const buttons = [
        h(NButton, { class:'ops-mini-button', size: 'small', onClick: () => void openQueue(a) }, () => t('gw.action_queue'))
      ]
      if (auth.isAdmin) {
        buttons.push(h(NButton, { class:'ops-mini-button', size: 'small', onClick: () => openEdit(a.id) }, () => t('gw.action_edit')))
        buttons.push(h(NButton, { class:'ops-mini-button', size: 'small', type: 'warning', onClick: () => onReload(a.id) }, () => t('gw.action_reload')))
        buttons.push(h(NButton, { class:'ops-mini-button', size: 'small', type: 'error', onClick: () => onDelete(a) }, () => t('gw.action_del')))
      }
      return h(NSpace, { size: 6, wrap: false }, () => buttons)
    }
  }
])
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <h1 class="ops-title">{{ t('gw.title') }}</h1>
        <p class="ops-subtitle">{{ t('gw.subtitle') }}</p>
      </div>
      <div class="ops-actions">
        <button v-if="auth.isAdmin" class="ops-button primary" @click="openCreate">{{ t('gw.register') }}</button>
        <button class="ops-button" @click="refresh">{{ t('gw.refresh') }}</button>
      </div>
    </div>

    <section class="ops-panel health-panel">
      <div class="health-strip compact">
        <div><span>{{ t('north.total_count') }}</span><strong>{{ apps.length }}</strong><small>{{ t('north.enabled') }} <b>{{ enabledCount }}</b></small></div>
        <div><span>{{ t('north.connected') }}</span><strong>{{ connectedCount }}</strong><small>{{ t('north.running') }} {{ runningCount }}</small></div>
        <div><span>{{ t('north.plugins') }}</span><strong>{{ extensions.length }}</strong><small>{{ t('north.schema_driven') }}</small></div>
        <div><span>{{ t('north.channel_types') }}</span><strong>{{ types.length }}</strong><small>{{ t('north.compile_registered') }}</small></div>
      </div>
    </section>

    <div class="ops-table-card">
      <n-data-table :columns="cols" :data="apps" :bordered="false" :pagination="apps.length > 20 ? { pageSize: 20 } : false" size="small" :scroll-x="1140" />
    </div>

    <n-modal v-model:show="showForm" class="ops-dialog" preset="dialog" :title="t(editing?'gw.edit_title':'gw.register_title')" :positive-text="t('gw.save')" :negative-text="t('gw.cancel')" @positive-click="onSubmit">
      <n-form :model="form" label-placement="left" label-width="160" size="small">
        <n-form-item :label="t('gw.name')" :required="true"><n-input v-model:value="form.name" /></n-form-item>
        <n-form-item :label="t('gw.desc')"><n-input v-model:value="form.description" /></n-form-item>
        <n-form-item :label="t('gw.type')" :required="true">
          <div style="width: 100%; display: flex; flex-direction: column; gap: 4px;">
            <n-select :value="form.type" :options="extensionOptions()" :disabled="!!editing" @update:value="changeType" />
            <span v-if="editing" style="font-size: 12px; color: var(--muted);">{{ t('gw.type_locked') }}</span>
          </div>
        </n-form-item>
        <n-form-item :label="t('gw.enabled')"><n-switch v-model:value="form.enabled" /></n-form-item>
        <n-divider>{{ t('gw.plugin_config') }}</n-divider>
        <!-- 动态显示插件自身描述 -->
        <n-p depth="3" v-if="pluginDesc(descriptorFor(form.type))" style="margin-bottom:12px; font-style:italic">
          {{ pluginDesc(descriptorFor(form.type)) }}
        </n-p>

        <!-- 选择 jetlinks-mqtt 北向插件时，动态提示其特有的网络架构与认证方式 -->
        <div v-if="form.type === 'jetlinks-mqtt'" class="ops-info">
          <h3>{{ t('gw.alert_title') }}</h3>
          <p>{{ t('gw.alert_text') }}</p>
        </div>

        <dynamic-config-form v-model="form.config!" :schema="schemaFor(form.type)" />

        <!-- 仅针对 jetlinks-mqtt 北向插件动态展示连接与子设备凭证提示 -->
        <n-p depth="3" v-if="form.type === 'jetlinks-mqtt'" class="ops-modal-note">{{ t('gw.tooltip') }}</n-p>
      </n-form>
    </n-modal>

    <!-- 待发队列检查器 -->
    <n-modal v-model:show="showQueue" class="ops-dialog ops-dialog-wide" preset="dialog" :title="`${t('queue.title')} · ${queueTarget?.name || ''}`">
      <n-spin :show="queueLoading">
        <div v-if="queueSnap" class="queue-inspector">
          <div class="queue-kpi-grid">
            <div class="queue-kpi"><span>{{ t('queue.disk_depth') }}</span><strong :class="{ warn: queueSnap.diskDepth > 0 }">{{ queueSnap.diskDepth }}</strong></div>
            <div class="queue-kpi"><span>{{ t('queue.disk_bytes') }}</span><strong>{{ formatBytes(queueSnap.diskBytes) }}</strong></div>
            <div class="queue-kpi"><span>{{ t('queue.mem_queued') }}</span><strong>{{ queueSnap.memoryQueued }}</strong></div>
            <div class="queue-kpi"><span>{{ t('queue.delivered') }}</span><strong class="good">{{ queueSnap.delivered }}</strong></div>
            <div class="queue-kpi"><span>{{ t('queue.replayed') }}</span><strong>{{ queueSnap.diskReplayed }}</strong></div>
            <div class="queue-kpi"><span>{{ t('queue.failed') }}</span><strong :class="{ bad: queueSnap.failed > 0 }">{{ queueSnap.failed }}</strong></div>
          </div>

          <div class="queue-meta-row">
            <span>{{ t('queue.dropped') }}: <b>{{ queueSnap.dropped }}</b></span>
            <span>{{ t('queue.spilled') }}: <b>{{ queueSnap.diskSpilled }}</b></span>
            <span>{{ t('queue.oldest') }}: <b>{{ queueSnap.oldestAt ? formatGoDateTime(queueSnap.oldestAt) : '—' }}</b></span>
            <span>{{ t('queue.newest') }}: <b>{{ queueSnap.newestAt ? formatGoDateTime(queueSnap.newestAt) : '—' }}</b></span>
          </div>

          <div v-if="!queueSnap.diskEnabled" class="ops-info" style="margin-bottom: 10px;">
            <p>{{ t('queue.disk_disabled') }}</p>
          </div>

          <div class="queue-toolbar">
            <span class="ops-modal-note">{{ t('queue.preview_note') }}</span>
            <n-space size="small">
              <n-button size="small" :loading="queueLoading" @click="queueTarget && loadQueueSnapshot(queueTarget.id)">{{ t('queue.refresh') }}</n-button>
              <n-button
                v-if="auth.isAdmin"
                size="small"
                type="primary"
                :disabled="!queueSnap.running || !queueSnap.connected || !queueSnap.diskEnabled"
                :loading="queueFlushing"
                @click="onFlushQueue"
              >
                {{ t('queue.flush') }}
              </n-button>
              <n-button
                v-if="auth.isAdmin"
                size="small"
                type="error"
                :disabled="!queueSnap.diskEnabled || queueSnap.diskDepth === 0"
                :loading="queueClearing"
                @click="onClearQueue"
              >
                {{ t('queue.clear') }}
              </n-button>
            </n-space>
          </div>

          <div v-if="queueSnap.items && queueSnap.items.length" class="ops-table-card queue-table-wrap">
            <n-data-table :columns="queueCols" :data="queueSnap.items" :bordered="false" :pagination="false" size="small" :scroll-x="860" />
          </div>
          <div v-else class="queue-empty">{{ t('queue.empty') }}</div>
        </div>
      </n-spin>
    </n-modal>
  </div>
</template>

<style scoped>
.health-panel { margin-bottom: 12px; }.health-strip.compact { display: grid; grid-template-columns: repeat(4, 1fr); }.health-strip.compact > div { min-height: 96px; padding: 16px; border-right: 1px solid var(--line); }.health-strip.compact > div:last-child { border-right: 0; }.health-strip span, .health-strip small { display: block; color: var(--muted); font-size: 13px; }.health-strip strong { display: block; margin: 9px 0 8px; color: var(--text-strong); font: 650 28px/1 var(--mono); }.health-strip small b { color: var(--cyan); }
.queue-inspector { display: flex; flex-direction: column; gap: 12px; }
.queue-kpi-grid { display: grid; grid-template-columns: repeat(6, 1fr); gap: 8px; }
.queue-kpi { padding: 10px 12px; border: 1px solid var(--line); border-radius: 4px; background: var(--surface-2); }
.queue-kpi span { display: block; font-size: 12px; color: var(--muted); }
.queue-kpi strong { display: block; margin-top: 6px; font: 650 20px/1.1 var(--mono); color: var(--text-strong); }
.queue-kpi strong.good { color: var(--green); }
.queue-kpi strong.warn { color: var(--amber); }
.queue-kpi strong.bad { color: var(--red); }
.queue-meta-row { display: flex; flex-wrap: wrap; gap: 16px; font-size: 12px; color: var(--muted); }
.queue-meta-row b { color: var(--text); font-family: var(--mono); font-weight: 600; }
.queue-toolbar { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.queue-table-wrap { max-height: 360px; overflow: auto; }
.queue-empty { padding: 20px; text-align: center; color: var(--dim); font-size: 13px; border: 1px dashed var(--line); border-radius: 4px; }
@media (max-width: 900px) { .health-strip.compact { grid-template-columns: repeat(2, 1fr); } .queue-kpi-grid { grid-template-columns: repeat(3, 1fr); } }
@media (max-width: 620px) { .health-strip.compact { grid-template-columns: 1fr; } .queue-kpi-grid { grid-template-columns: repeat(2, 1fr); } .ops-actions { flex-wrap: wrap; } }
</style>
