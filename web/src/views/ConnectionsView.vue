<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, h, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton, NInput, NSelect, NSwitch, NSpace, NTag, useMessage, useDialog, NDataTable, NModal, NForm, NFormItem, NP, type DataTableColumns } from 'naive-ui'
import {
  listDriverExtensions,
  listConnections,
  deleteConnection,
  createConnection,
  updateConnection,
  getConnection,
  configDefaults,
  getConnectionTrace,
  toggleConnectionTrace,
  clearConnectionTrace,
  browseConnectionNodes,
  type ExtensionDescriptor,
  type Connection,
  type ConnectionTraceState,
  type BrowseNode
} from '@/api'
import { useI18n } from '@/i18n'
import { useOperations } from '@/composables/useOperations'
import DynamicConfigForm from '@/components/DynamicConfigForm.vue'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const msg = useMessage()
const dialog = useDialog()
const extensions = ref<ExtensionDescriptor[]>([])

// 接入 useOperations 共享状态
const { data, connectedConnections, enabledConnections, refresh: refreshOps } = useOperations(5000)

const connections = ref<Connection[]>([])

async function loadConnections() {
  try {
    const res = await listConnections()
    connections.value = res.items || []
  } catch (err: any) {
    msg.error(err.message || t('common.load_failed'))
  }
}

// 新建
const showCreate = ref(false)
const formNew = ref<Partial<Connection>>({ driver: 'modbus-tcp', enabled: true, config: {} })
// 编辑
const showEdit = ref(false)
const editingId = ref('')
const formEdit = ref<Partial<Connection>>({})

async function refresh() {
  await loadConnections()
  await refreshOps()
}

const schemaFor = (driver?: string) => extensions.value.find(item => item.type === driver)?.connectionSchema || []
const driverOptions = () => extensions.value.map(item => ({ label: item.name, value: item.type }))

function changeDriver(form: Partial<Connection>, driver: string) {
  form.driver = driver
  form.config = configDefaults(schemaFor(driver))
}

function openCreate() {
  formNew.value = { driver: 'modbus-tcp', enabled: true, config: configDefaults(schemaFor('modbus-tcp')) }
  showCreate.value = true
}

async function loadDrivers() {
  extensions.value = (await listDriverExtensions()).items || []
  formNew.value.config = configDefaults(schemaFor(formNew.value.driver), formNew.value.config)
}

async function openTraceFromQuery() {
  const traceID = String(route.query.trace || '')
  if (!traceID) return
  const conn = connections.value.find(item => item.id === traceID)
  if (conn) await openTrace(conn)
}

onMounted(async () => {
  await loadDrivers()
  await loadConnections()
  await openTraceFromQuery()
})

watch(() => route.query.trace, () => { void openTraceFromQuery() })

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

async function onCreate() {
  if (!formNew.value.name || !formNew.value.driver) {
    msg.warning(t('conn.required'))
    return
  }
  if (!validateConfig(formNew.value.config, schemaFor(formNew.value.driver))) return
  try {
    await createConnection(formNew.value)
    msg.success(t('conn.registered'))
    showCreate.value = false
    formNew.value = { driver: 'modbus-tcp', enabled: true, config: configDefaults(schemaFor('modbus-tcp')) }
    refresh()
  } catch (err: any) {
    msg.error(err.message || t('common.create_failed'))
  }
}

async function openEdit(id: string) {
  try {
    const c = await getConnection(id)
    editingId.value = id
    showEdit.value = true
    formEdit.value = {
      name: c.name,
      description: c.description || '',
      driver: c.driver,
      enabled: c.enabled,
      config: c.config || {}
    }
  } catch (err: any) {
    msg.error(err.message || t('common.load_failed'))
  }
}

async function onSaveEdit() {
  if (!formEdit.value.name || !formEdit.value.driver) {
    msg.warning(t('conn.required'))
    return
  }
  if (!validateConfig(formEdit.value.config, schemaFor(formEdit.value.driver))) return
  try {
    await updateConnection(editingId.value, formEdit.value)
    msg.success(t('conn.reloaded'))
    showEdit.value = false
    refresh()
  } catch (err: any) {
    msg.error(err.message || t('common.save_failed'))
  }
}

function onDelete(id: string) {
  dialog.warning({
    title: t('gw.action_del'),
    content: t('gw.delete_confirm'),
    positiveText: 'OK',
    negativeText: 'Cancel',
    onPositiveClick: async () => {
      try {
        await deleteConnection(id)
        msg.success(t('conn.removed'))
        refresh()
      } catch (err: any) {
        msg.error(err.message || t('common.delete_failed'))
      }
    }
  })
}

// Packet Trace 抓包
const showTrace = ref(false)
const traceConn = ref<Connection | null>(null)
const traceState = ref<ConnectionTraceState | null>(null)
const traceLoading = ref(false)
let traceTimer: number | undefined

function stopTracePolling() {
  if (traceTimer) {
    window.clearInterval(traceTimer)
    traceTimer = undefined
  }
}

async function fetchTrace() {
  if (!traceConn.value) return
  try {
    traceState.value = await getConnectionTrace(traceConn.value.id)
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  }
}

async function openTrace(conn: Connection) {
  traceConn.value = conn
  traceState.value = null
  showTrace.value = true
  traceLoading.value = true
  await fetchTrace()
  traceLoading.value = false
  stopTracePolling()
  traceTimer = window.setInterval(() => {
    if (showTrace.value && traceState.value?.enabled && !document.hidden) {
      void fetchTrace()
    }
  }, 2000)
}

async function onToggleTrace() {
  if (!traceConn.value) return
  const next = !(traceState.value?.enabled)
  traceLoading.value = true
  try {
    await toggleConnectionTrace(traceConn.value.id, next)
    await fetchTrace()
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.save_failed'))
  } finally {
    traceLoading.value = false
  }
}

async function onClearTrace() {
  if (!traceConn.value) return
  try {
    await clearConnectionTrace(traceConn.value.id)
    await fetchTrace()
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.save_failed'))
  }
}

function closeTrace() {
  showTrace.value = false
  stopTracePolling()
}

// Connection Browse 节点浏览
const showBrowse = ref(false)
const browseConn = ref<Connection | null>(null)
const browseStack = ref<{ id: string; name: string }[]>([])
const browseItems = ref<BrowseNode[]>([])
const browseLoading = ref(false)

async function loadBrowse(nodeId = '') {
  if (!browseConn.value) return
  browseLoading.value = true
  try {
    browseItems.value = await browseConnectionNodes(browseConn.value.id, nodeId)
  } catch (err: any) {
    browseItems.value = []
    msg.error(err?.response?.data?.error || err?.message || t('conn.browse_empty'))
  } finally {
    browseLoading.value = false
  }
}

async function openBrowseConn(conn: Connection) {
  browseConn.value = conn
  browseStack.value = []
  showBrowse.value = true
  await loadBrowse('')
}

async function enterBrowseFolder(node: BrowseNode) {
  if (!node.folder) return
  browseStack.value.push({ id: node.id, name: node.name })
  await loadBrowse(node.id)
}

async function browseParent() {
  browseStack.value.pop()
  const parent = browseStack.value[browseStack.value.length - 1]
  await loadBrowse(parent ? parent.id : '')
}

onUnmounted(() => {
  stopTracePolling()
})

const cols: DataTableColumns<Connection> = [
  { title: 'ID', key: 'id', width: 140, render: (c: Connection) => h('code', { class: 'ops-mono', style: 'color:var(--amber);font-size:11px' }, c.id.slice(0, 12) + '…') },
  { title: t('conn.col_name'), key: 'name', minWidth: 150, ellipsis: { tooltip: true }, render: (c: Connection) => h('span', { style: 'font-weight:600;color:var(--text-strong);white-space:nowrap;' }, c.name) },
  { title: t('conn.col_driver'), key: 'driver', width: 130, render: (c: Connection) => h('span', { class: 'ops-tag amber' }, c.driver) },
  {
    title: t('conn.col_status'),
    key: 'status',
    width: 90,
    render: (c: Connection) => {
      if (!c.enabled) return h('span', { class: 'ops-state dead' }, t('devices.status_off'))
      // 从 operations 全局缓存中提取该通道的实时连通性状态
      const connInfo = data.value.connections?.find(conn => conn.id === c.id)
      const connected = connInfo ? connInfo.connected : false
      return h('span', { class: 'ops-state ' + (connected ? 'live' : 'dead') }, t(connected ? 'devices.status_live' : 'devices.status_off'))
    }
  },
  { title: t('conn.desc'), key: 'description', minWidth: 140, ellipsis: { tooltip: true } },
  {
    title: t('conn.col_actions'),
    key: 'action',
    width: 310,
    render: (c: Connection) => h(NSpace, { size: 6, wrap: false }, () => [
      h(NButton, { class: 'ops-mini-button', size: 'small', onClick: () => openEdit(c.id) }, () => t('devices.action_edit')),
      h(NButton, { class: 'ops-mini-button', size: 'small', type: 'info', onClick: () => openTrace(c) }, () => t('conn.trace')),
      h(NButton, { class: 'ops-mini-button', size: 'small', onClick: () => openBrowseConn(c) }, () => t('conn.browse')),
      h(NButton, { class: 'ops-mini-button', size: 'small', type: 'error', onClick: () => onDelete(c.id) }, () => t('devices.action_del'))
    ])
  }
]
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <h1 class="ops-title">{{ t('conn.title') }}</h1>
        <p class="ops-subtitle">{{ t('conn.subtitle') }}</p>
      </div>
      <div class="ops-actions">
        <button class="ops-button primary" @click="openCreate">{{ t('conn.register') }}</button>
        <button class="ops-button" @click="refresh">{{ t('devices.refresh') }}</button>
      </div>
    </div>
    
	<!-- 南向连接运行状态指标条 -->
    <section class="ops-panel health-panel">
      <div class="health-strip compact">
        <div><span>{{ t('conn.total_count') }}</span><strong>{{ data.connections?.length || 0 }}</strong><small>{{ t('conn.enabled') }} <b>{{ enabledConnections }}</b></small></div>
        <div><span>{{ t('conn.online_running') }}</span><strong>{{ connectedConnections }}</strong><small>{{ t('conn.offline') }} {{ Math.max((data.connections?.length || 0) - connectedConnections, 0) }}</small></div>
        <div><span>{{ t('conn.sub_groups') }}</span><strong>{{ data.groups?.length || 0 }}</strong><small>{{ t('conn.shared_desc') }}</small></div>
        <div><span>{{ t('conn.support_south') }}</span><strong>{{ data.driverPlugins?.length || 0 }}</strong><small>{{ t('conn.support_protocols') }}</small></div>
      </div>
    </section>

    <div class="ops-table-card">
      <n-data-table :columns="cols" :data="connections" :bordered="false" :pagination="false" size="small" :scroll-x="1080" />
    </div>

    <!-- 新建 -->
    <n-modal v-model:show="showCreate" class="ops-dialog" preset="dialog" :title="t('conn.register_title')" :positive-text="t('conn.register')" :negative-text="t('conn.cancel')" @positive-click="onCreate">
      <n-form :model="formNew" label-placement="left" label-width="160" size="small">
        <n-form-item :label="t('conn.name')" :required="true"><n-input v-model:value="formNew.name" /></n-form-item>
        <n-form-item :label="t('conn.driver')" :required="true"><n-select :value="formNew.driver" :options="driverOptions()" @update:value="changeDriver(formNew, $event)" /></n-form-item>
        <dynamic-config-form v-model="formNew.config!" :schema="schemaFor(formNew.driver)" />
        <n-p depth="3" class="ops-modal-note">{{ t('conn.tooltip') }}</n-p>
      </n-form>
    </n-modal>

    <!-- 编辑 -->
    <n-modal v-model:show="showEdit" class="ops-dialog" preset="dialog" :title="t('conn.edit_title')" :positive-text="t('conn.save')" :negative-text="t('conn.cancel')" @positive-click="onSaveEdit">
      <n-form v-if="editingId" :model="formEdit" label-placement="left" label-width="160" size="small">
        <n-form-item :label="t('conn.name')" :required="true"><n-input v-model:value="formEdit.name" /></n-form-item>
        <n-form-item :label="t('conn.desc')"><n-input v-model:value="formEdit.description" /></n-form-item>
        <n-form-item :label="t('conn.driver')" :required="true"><n-select :value="formEdit.driver" :options="driverOptions()" @update:value="changeDriver(formEdit, $event)" /></n-form-item>
        <n-form-item :label="t('gw.enabled')"><n-switch v-model:value="formEdit.enabled" /></n-form-item>
        <dynamic-config-form v-model="formEdit.config!" :schema="schemaFor(formEdit.driver)" />
      </n-form>
    </n-modal>

    <!-- 原始报文抓包 -->
    <n-modal :show="showTrace" class="ops-dialog ops-dialog-wide" preset="dialog" :title="`${t('conn.trace_title')}: ${traceConn?.name || ''}`" @update:show="(v: boolean) => { if (!v) closeTrace() }">
      <div style="display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 12px; flex-wrap: wrap;">
        <n-space size="small">
          <n-button size="small" :type="traceState?.enabled ? 'warning' : 'primary'" :loading="traceLoading" @click="onToggleTrace">
            {{ t(traceState?.enabled ? 'conn.trace_disable' : 'conn.trace_enable') }}
          </n-button>
          <n-button size="small" @click="fetchTrace">{{ t('conn.trace_refresh') }}</n-button>
          <n-button size="small" type="error" @click="onClearTrace">{{ t('conn.trace_clear') }}</n-button>
        </n-space>
        <span class="ops-mono" style="font-size: 12px; color: var(--muted);">
          {{ traceState?.frames?.length || 0 }} / {{ traceState?.capacity || 200 }}
        </span>
      </div>
      <div style="max-height: 420px; overflow: auto; border: 1px solid var(--line);">
        <table class="ops-table">
          <thead>
            <tr>
              <th>{{ t('conn.trace_time') }}</th>
              <th>{{ t('conn.trace_dir') }}</th>
              <th>{{ t('conn.trace_len') }}</th>
              <th>{{ t('conn.trace_hex') }}</th>
              <th>{{ t('conn.trace_note') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="fr in [...(traceState?.frames || [])].reverse()" :key="fr.id">
              <td class="ops-mono" style="font-size: 11px; white-space: nowrap;">{{ fr.timestamp?.slice(11, 23) || fr.timestamp }}</td>
              <td><span :class="fr.direction === 'tx' ? 'ops-badge-tx' : 'ops-badge-rx'">{{ fr.direction.toUpperCase() }}</span></td>
              <td class="ops-mono">{{ fr.len }}B</td>
              <td><code class="ops-hex-block">{{ fr.hex }}</code></td>
              <td style="font-size: 12px; color: var(--muted);">{{ fr.note || '—' }}</td>
            </tr>
          </tbody>
        </table>
        <div v-if="!traceState?.frames?.length" class="ops-empty">{{ t('conn.trace_empty') }}</div>
      </div>
    </n-modal>

    <!-- 连接节点浏览 -->
    <n-modal v-model:show="showBrowse" class="ops-dialog ops-dialog-wide" preset="dialog" :title="`${t('conn.browse_title')}: ${browseConn?.name || ''}`">
      <div style="display: flex; align-items: center; justify-content: space-between; margin-bottom: 10px;">
        <div class="ops-mono" style="font-size: 12px; color: var(--muted);">
          / {{ browseStack.map(s => s.name).join(' / ') }}
        </div>
        <n-button size="small" :disabled="!browseStack.length || browseLoading" @click="browseParent">{{ t('conn.browse_parent') }}</n-button>
      </div>
      <div style="max-height: 400px; overflow: auto; border: 1px solid var(--line);">
        <table class="ops-table">
          <thead>
            <tr>
              <th>NAME</th>
              <th>NODE ID</th>
              <th>TYPE</th>
              <th>ACCESS</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="node in browseItems" :key="node.id" :style="node.folder ? 'cursor:pointer' : ''" @click="node.folder && enterBrowseFolder(node)">
              <td>
                <n-tag size="small" :type="node.folder ? 'info' : 'default'" style="margin-right: 6px;">{{ node.folder ? 'DIR' : 'VAR' }}</n-tag>
                <strong>{{ node.name }}</strong>
              </td>
              <td><code class="ops-mono" style="font-size: 12px;">{{ node.id }}</code></td>
              <td>{{ node.type || '—' }}</td>
              <td>{{ (node.accessModes || []).join(', ') || '—' }}</td>
            </tr>
          </tbody>
        </table>
        <div v-if="!browseLoading && !browseItems.length" class="ops-empty">{{ t('conn.browse_empty') }}</div>
      </div>
    </n-modal>
  </div>
</template>

<style scoped>
.health-panel { margin-bottom: 12px; }
.health-strip.compact { display: grid; grid-template-columns: repeat(4, 1fr); }
.health-strip.compact > div { min-height: 96px; padding: 16px; border-right: 1px solid var(--line); }
.health-strip.compact > div:last-child { border-right: 0; }
.health-strip span, .health-strip small { display: block; color: var(--muted); font-size: 13px; }
.health-strip strong { display: block; margin: 9px 0 8px; color: #eef4f6; font: 650 28px/1 var(--mono); }
.health-strip small b { color: var(--cyan); }
@media (max-width: 900px) { .health-strip.compact { grid-template-columns: repeat(2, 1fr); } }
@media (max-width: 620px) { .health-strip.compact { grid-template-columns: 1fr; } }
.ops-modal-note { margin-top: 12px; font-size: 12px; color: var(--muted); }
</style>
