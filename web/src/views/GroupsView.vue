<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, h } from 'vue'
import { useRouter } from 'vue-router'
import { NButton, NInput, NInputNumber, NSelect, NSwitch, NSpace, useMessage, useDialog, NDataTable, NModal, NForm, NFormItem, NP, NCheckbox, type DataTableColumns } from 'naive-ui'
import {
  listGroups,
  listDriverExtensions,
  listNorthExtensions,
  deleteGroup,
  reloadGroup,
  createGroup,
  updateGroup,
  getGroup,
  listNorthApps,
  listConnections,
  listTemplates,
  applyTemplate,
  configDefaults,
  type ExtensionDescriptor,
  type Group,
  type GroupNorthAppBinding,
  type Connection,
  type NorthAppStatus,
  type DeviceTemplate
} from '@/api'
import { useI18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import { apiErrorMessage } from '@/utils/error'
import DynamicConfigForm from '@/components/DynamicConfigForm.vue'

const { t } = useI18n()
const auth = useAuthStore()
const router = useRouter()
const msg = useMessage()
const dialog = useDialog()
const groups = ref<Group[]>([])
const connections = ref<Connection[]>([])
const extensions = ref<ExtensionDescriptor[]>([])
const northExtensions = ref<ExtensionDescriptor[]>([])
const northApps = ref<NorthAppStatus[]>([])
const templates = ref<DeviceTemplate[]>([])
const statusMap = ref<Record<string, boolean>>({})

function supportsSubscribe(driver?: string): boolean {
  if (!driver) return false
  return extensions.value.find(item => item.type === driver)?.capabilities?.includes('subscribe') ?? false
}

function modeOptionsFor(driver?: string) {
  const canSub = supportsSubscribe(driver)
  return [
    { label: t('groups.mode_poll'), value: 'poll' },
    { label: t('groups.mode_subscribe'), value: 'subscribe', disabled: !canSub }
  ]
}

function bindingSchemaForApp(appId: string) {
  const app = northApps.value.find(a => a.id === appId)
  if (!app) return []
  return northExtensions.value.find(e => e.type === app.type)?.bindingSchema || []
}

const isAppSelected = (form: any, appId: string) => {
  return form.northAppIds && form.northAppIds.includes(appId)
}

const toggleAppSelection = (form: any, appId: string) => {
  if (!form.northAppIds) {
    form.northAppIds = []
  }
  if (!form.bindingConfigs) {
    form.bindingConfigs = {}
  }
  const idx = form.northAppIds.indexOf(appId)
  if (idx > -1) {
    form.northAppIds.splice(idx, 1)
  } else {
    form.northAppIds.push(appId)
    const schema = bindingSchemaForApp(appId)
    const seed = form.bindingConfigs[appId] || {}
    const app = northApps.value.find(a => a.id === appId)
    if (app?.type === 'jetlinks-mqtt' && form.device) {
      if (!seed.productId && form.device.productId) seed.productId = form.device.productId
      if (!seed.deviceId && form.device.deviceId) seed.deviceId = form.device.deviceId
    }
    form.bindingConfigs[appId] = configDefaults(schema, seed)
  }
}

// 新建
const showCreate = ref(false)
const formNew = ref<any>({ name: '', description: '', connectionId: '', mode: 'poll', intervalMs: 1000, enabled: true, config: {}, device: { productId: '', deviceId: '' }, northAppIds: [], bindingConfigs: {} })
// 编辑
const showEdit = ref(false)
const editingId = ref('')
const originalEditDriver = ref('')
const formEdit = ref<any>({})

// 从模板创建
const showFromTemplate = ref(false)
const tplLoading = ref(false)
const formTpl = ref<{ templateId: string; connectionId: string; name: string; intervalMs: number; mode: 'poll' | 'subscribe'; addressOffset: number; productId: string; deviceId: string }>({
  templateId: '',
  connectionId: '',
  name: '',
  intervalMs: 1000,
  mode: 'poll',
  addressOffset: 0,
  productId: '',
  deviceId: ''
})

async function refresh() {
  try {
    const r = await listGroups()
    groups.value = (r.items || []) as Group[]
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  }
}

async function loadConnections() {
  try {
    const r = await listConnections()
    connections.value = (r.items || []) as Connection[]
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  }
}

const schemaFor = (driver?: string) => extensions.value.find(item => item.type === driver)?.configSchema || []
const connectionOptions = computed(() => connections.value.map(c => ({ label: `${c.name} (${c.driver})`, value: c.id })))
const selectedTemplate = computed(() => templates.value.find(tpl => tpl.id === formTpl.value.templateId))
const compatibleConnectionOptions = computed(() => {
  const drv = selectedTemplate.value?.driver
  return connections.value
    .filter(c => !drv || c.driver === drv)
    .map(c => ({ label: `${c.name} (${c.driver})`, value: c.id }))
})
const templateOptions = computed(() => templates.value.map(tpl => ({ label: `${tpl.name} (${tpl.driver}, ${tpl.tags?.length || 0} tags)`, value: tpl.id })))

function onConnectionChange(form: Partial<Group>, connId: string) {
  form.connectionId = connId
  const conn = connections.value.find(c => c.id === connId)
  if (conn) {
    form.driver = conn.driver
    form.config = configDefaults(schemaFor(conn.driver))
    if (form.mode === 'subscribe' && !supportsSubscribe(conn.driver)) {
      form.mode = 'poll'
    }
  } else {
    form.driver = undefined
    form.config = {}
  }
}

function openCreate() {
  formNew.value = {
    name: '',
    description: '',
    connectionId: '',
    mode: 'poll',
    intervalMs: 1000,
    enabled: true,
    config: {},
    device: { productId: '', deviceId: '' },
    northAppIds: [],
    bindingConfigs: {}
  }
  showCreate.value = true
}

async function openFromTemplate() {
  try {
    templates.value = await listTemplates()
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
    return
  }
  const firstTpl = templates.value[0]
  const firstConn = firstTpl ? connections.value.find(c => c.driver === firstTpl.driver) : undefined
  formTpl.value = {
    templateId: firstTpl?.id || '',
    connectionId: firstConn?.id || '',
    name: firstTpl ? `${firstTpl.name}-1` : '',
    intervalMs: 1000,
    mode: 'poll',
    addressOffset: 0,
    productId: '',
    deviceId: ''
  }
  showFromTemplate.value = true
}

function onSelectTemplate(tplId: string) {
  formTpl.value.templateId = tplId
  const tpl = templates.value.find(x => x.id === tplId)
  if (tpl) {
    const compat = connections.value.find(c => c.driver === tpl.driver)
    formTpl.value.connectionId = compat?.id || ''
    if (formTpl.value.mode === 'subscribe' && !supportsSubscribe(tpl.driver)) {
      formTpl.value.mode = 'poll'
    }
    if (!formTpl.value.name) {
      formTpl.value.name = `${tpl.name}-1`
    }
  }
}

async function onApplyTemplate() {
  if (!formTpl.value.templateId || !formTpl.value.connectionId) {
    msg.warning(t('devices.required'))
    return false
  }
  const isPoll = formTpl.value.mode !== 'subscribe'
  if (isPoll && (formTpl.value.intervalMs === undefined || formTpl.value.intervalMs === null || formTpl.value.intervalMs < 100)) {
    msg.warning(t('devices.interval') + ' ' + t('gw.required_field'))
    return false
  }
  tplLoading.value = true
  try {
    await applyTemplate(formTpl.value.templateId, {
      connectionId: formTpl.value.connectionId,
      name: formTpl.value.name || undefined,
      intervalMs: formTpl.value.intervalMs ?? 0,
      mode: formTpl.value.mode,
      addressOffset: formTpl.value.addressOffset || 0,
      device: formTpl.value.productId || formTpl.value.deviceId ? {
        productId: formTpl.value.productId,
        deviceId: formTpl.value.deviceId
      } : undefined
    })
    msg.success(t('tpl.apply_success'))
    showFromTemplate.value = false
    await refresh()
    loadStatus()
    return true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.create_failed')))
    return false
  } finally {
    tplLoading.value = false
  }
}

async function loadDrivers() {
  extensions.value = (await listDriverExtensions()).items || []
}

async function loadNorthExtensions() {
  northExtensions.value = (await listNorthExtensions()).items || []
}

async function loadNorthApps() {
  northApps.value = (await listNorthApps()).items || []
}

async function loadStatus() {
  try {
    const { status: stFn } = await import('@/api')
    const s = await stFn()
    for (const [gid, drv] of Object.entries(s.drivers || {})) {
      statusMap.value[gid] = (drv as any)?.connected || false
    }
  } catch {}
}

let statusInterval: number | undefined
onMounted(() => {
  refresh()
  loadConnections()
  loadDrivers()
  loadNorthExtensions()
  loadNorthApps()
  loadStatus()
  statusInterval = window.setInterval(() => {
    if (!document.hidden) void loadStatus()
  }, 5000)
})

onUnmounted(() => {
  if (statusInterval) {
    clearInterval(statusInterval)
  }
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

function buildBindingsPayload(form: any, groupId = ''): GroupNorthAppBinding[] {
  const ids: string[] = (form.northAppIds || []).filter(Boolean)
  return ids.map(appId => ({
    groupId,
    northAppId: appId,
    config: { ...(form.bindingConfigs?.[appId] || {}) }
  }))
}

function syncDeviceFromBindings(form: any, bindings: GroupNorthAppBinding[]) {
  const device = { ...(form.device || { productId: '', deviceId: '' }) }
  for (const b of bindings) {
    const app = northApps.value.find(a => a.id === b.northAppId)
    if (app?.type === 'jetlinks-mqtt') {
      if (b.config?.productId) device.productId = String(b.config.productId)
      if (b.config?.deviceId) device.deviceId = String(b.config.deviceId)
      break
    }
  }
  return device
}

async function onCreate() {
  if (!formNew.value.name || !formNew.value.connectionId) {
    msg.warning(t('devices.required'))
    return false
  }
  const isPoll = formNew.value.mode !== 'subscribe'
  if (isPoll && (formNew.value.intervalMs === undefined || formNew.value.intervalMs === null || formNew.value.intervalMs < 100)) {
    msg.warning(t('devices.interval') + ' ' + t('gw.required_field'))
    return false
  }
  const bindings = buildBindingsPayload(formNew.value)
  for (const b of bindings) {
    const schema = bindingSchemaForApp(b.northAppId)
    if (!validateConfig(b.config, schema)) return false
  }
  if (!validateConfig(formNew.value.config, schemaFor(formNew.value.driver))) return false
  try {
    const payload = { ...formNew.value }
    payload.intervalMs = payload.intervalMs ?? 0
    payload.northAppId = bindings.map(b => b.northAppId).join(',')
    payload.bindings = bindings
    payload.device = syncDeviceFromBindings(formNew.value, bindings)
    delete payload.northAppIds
    delete payload.bindingConfigs

    await createGroup(payload)
    msg.success(t('devices.registered'))
    showCreate.value = false
    await refresh()
    loadStatus()
    return true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.create_failed')))
    return false
  }
}

async function openEdit(id: string) {
  try {
    const g = await getGroup(id)
    editingId.value = id
    originalEditDriver.value = g.driver || ''
    const appIds = g.bindings?.length
      ? g.bindings.map(b => b.northAppId)
      : (g.northAppId ? g.northAppId.split(',').filter(Boolean) : [])
    const bindingConfigs: Record<string, Record<string, any>> = {}
    for (const appId of appIds) {
      const existing = g.bindings?.find(b => b.northAppId === appId)?.config || {}
      const seed = { ...existing }
      const app = northApps.value.find(a => a.id === appId)
      if (app?.type === 'jetlinks-mqtt' && g.device) {
        if (!seed.productId && g.device.productId) seed.productId = g.device.productId
        if (!seed.deviceId && g.device.deviceId) seed.deviceId = g.device.deviceId
      }
      bindingConfigs[appId] = configDefaults(bindingSchemaForApp(appId), seed)
    }
    formEdit.value = {
      name: g.name,
      description: g.description || '',
      connectionId: g.connectionId,
      driver: g.driver,
      mode: g.mode || 'poll',
      intervalMs: g.intervalMs,
      enabled: g.enabled,
      northAppIds: appIds,
      bindingConfigs,
      config: g.config || {},
      device: g.device || { productId: '', deviceId: '' }
    }
    showEdit.value = true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  }
}

async function onSaveEdit() {
  if (!formEdit.value.name || !formEdit.value.connectionId) {
    msg.warning(t('devices.required'))
    return false
  }
  const isPoll = formEdit.value.mode !== 'subscribe'
  if (isPoll && (formEdit.value.intervalMs === undefined || formEdit.value.intervalMs === null || formEdit.value.intervalMs < 100)) {
    msg.warning(t('devices.interval') + ' ' + t('gw.required_field'))
    return false
  }
  const bindings = buildBindingsPayload(formEdit.value, editingId.value)
  for (const b of bindings) {
    const schema = bindingSchemaForApp(b.northAppId)
    if (!validateConfig(b.config, schema)) return false
  }
  if (!validateConfig(formEdit.value.config, schemaFor(formEdit.value.driver))) return false
  try {
    const payload = { ...formEdit.value }
    payload.intervalMs = payload.intervalMs ?? 0
    payload.northAppId = bindings.map(b => b.northAppId).join(',')
    payload.bindings = bindings
    payload.device = syncDeviceFromBindings(formEdit.value, bindings)
    delete payload.northAppIds
    delete payload.bindingConfigs

    await updateGroup(editingId.value, payload)
    msg.success(t('groups.saved'))
    showEdit.value = false
    await refresh()
    loadStatus()
    return true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.save_failed')))
    return false
  }
}

function onDelete(g: Group) {
  dialog.warning({
    title: t('gw.action_del'),
    content: t('common.delete_confirm_named').replace('{name}', g.name),
    positiveText: t('tags.confirm'),
    negativeText: t('devices.cancel'),
    onPositiveClick: async () => {
      try {
        await deleteGroup(g.id)
        msg.success(t('devices.removed'))
        refresh()
      } catch (err: any) {
        msg.error(apiErrorMessage(err, t('common.delete_failed')))
      }
    }
  })
}

async function onReload(id: string) {
  try {
    await reloadGroup(id)
    msg.success(t('devices.reloaded'))
    refresh()
    loadStatus()
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.reload_failed')))
  }
}

const connLabel = (id: string) => connections.value.find(x => x.id === id)?.name || id.slice(0, 8)
const enabledCount = computed(() => groups.value.filter(item => item.enabled).length)
const connectedCount = computed(() => groups.value.filter(item => statusMap.value[item.id] === true).length)
const linkedCount = computed(() => groups.value.filter(item => item.northAppId).length)

const cols = computed<DataTableColumns<Group>>(() => [
  { title: 'ID', key: 'id', width: 120, render: (g: Group) => h('code', { class: 'ops-mono', style: 'color:var(--amber);font-size:11px' }, g.id.slice(0, 10) + '…') },
  {
    title: t('devices.col_name'),
    key: 'name',
    minWidth: 140,
    ellipsis: { tooltip: true },
    render: (g: Group) => h('span', {
      style: 'font-weight:600;color:var(--cyan);white-space:nowrap;cursor:pointer;',
      onClick: () => router.push(`/groups/${g.id}`)
    }, g.name)
  },
  { title: t('devices.connection'), key: 'connectionId', width: 130, render: (g: Group) => h('span', { class: 'ops-tag cyan' }, connLabel(g.connectionId)) },
  { title: t('devices.col_driver'), key: 'driver', width: 100, render: (g: Group) => h('span', { class: 'ops-tag amber' }, g.driver || '--') },
  { title: t('groups.mode'), key: 'mode', width: 95, render: (g: Group) => h('span', { class: 'ops-tag dim' }, g.mode || 'poll') },
  { title: t('devices.col_interval'), key: 'intervalMs', width: 90, render: (g: Group) => h('code', { class: 'ops-mono', style: 'color:var(--cyan)' }, g.intervalMs + 'ms') },
  {
    title: t('devices.gateway'),
    key: 'northAppId',
    minWidth: 150,
    width: 170,
    render: (g: Group) => {
      if (!g.northAppId) {
        return h('span', { class: 'ops-tag dim' }, t('devices.gateway_none'))
      }
      const ids = g.northAppId.split(',').filter(Boolean)
      if (ids.length === 0) {
        return h('span', { class: 'ops-tag dim' }, t('devices.gateway_none'))
      }
      return h(NSpace, { size: [4, 4], wrap: true, style: 'white-space: normal;' }, () => ids.map(id => {
        const app = northApps.value.find(a => a.id === id)
        const name = app ? app.name : id.slice(0, 8)
        return h('span', { class: 'ops-tag cyan' }, name)
      }))
    }
  },
  {
    title: t('devices.col_status'),
    key: 'status',
    width: 90,
    render: (g: Group) => {
      if (!g.enabled) return h('span', { class: 'ops-state dead' }, t('state.disabled'))
      const c = statusMap.value[g.id] === true
      return h('span', { class: 'ops-state ' + (c ? 'live' : 'err') }, t(c ? 'state.connected' : 'state.disconnected'))
    }
  },
  {
    title: t('devices.col_actions'),
    key: 'action',
    width: 260,
    render: (g: Group) => {
      const buttons = [
        h(NButton, { class: 'ops-mini-button', size: 'small', type: 'info', onClick: () => router.push(`/groups/${g.id}`) }, () => t('devices.action_tags'))
      ]
      if (auth.isAdmin) {
        buttons.push(h(NButton, { class: 'ops-mini-button', size: 'small', onClick: () => openEdit(g.id) }, () => t('devices.action_edit')))
        buttons.push(h(NButton, { class: 'ops-mini-button', size: 'small', type: 'warning', onClick: () => onReload(g.id) }, () => t('devices.action_reload')))
        buttons.push(h(NButton, { class: 'ops-mini-button', size: 'small', type: 'error', onClick: () => onDelete(g) }, () => t('devices.action_del')))
      }
      return h(NSpace, { size: 5, wrap: false }, () => buttons)
    }
  }
])
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <h1 class="ops-title">{{ t('devices.title') }}</h1>
        <p class="ops-subtitle">{{ t('devices.subtitle') }}</p>
      </div>
      <div class="ops-actions">
        <button v-if="auth.isAdmin" class="ops-button primary" @click="openCreate">{{ t('devices.register') }}</button>
        <button v-if="auth.isAdmin" class="ops-button" @click="openFromTemplate">{{ t('groups.from_template') }}</button>
        <button class="ops-button" @click="refresh">{{ t('devices.refresh') }}</button>
        <button class="ops-button" @click="router.push('/northbound')">{{ t('devices.gw_config') }}</button>
      </div>
    </div>
    <section class="ops-panel health-panel">
      <div class="health-strip compact">
        <div><span>{{ t('groups.total_count') }}</span><strong>{{ groups.length }}</strong><small>{{ t('groups.enabled') }} <b>{{ enabledCount }}</b></small></div>
        <div><span>{{ t('groups.online_running') }}</span><strong>{{ connectedCount }}</strong><small>{{ t('groups.offline') }} {{ Math.max(enabledCount - connectedCount, 0) }}</small></div>
        <div><span>{{ t('groups.associated_conns') }}</span><strong>{{ connections.length }}</strong><small>{{ t('groups.shared_desc') }}</small></div>
        <div><span>{{ t('groups.bound_north') }}</span><strong>{{ linkedCount }}</strong><small>{{ t('groups.bound_desc') }}</small></div>
      </div>
    </section>
    <div class="ops-table-card">
      <n-data-table :columns="cols" :data="groups" :bordered="false" :pagination="groups.length > 20 ? { pageSize: 20 } : false" size="small" :scroll-x="1140" />
    </div>

    <!-- 新建 -->
    <n-modal v-model:show="showCreate" class="ops-dialog" preset="dialog" :title="t('devices.register_title')" :positive-text="t('devices.register_btn')" :negative-text="t('devices.cancel')" @positive-click="onCreate">
      <n-form :model="formNew" label-placement="left" label-width="160" size="small">
        <n-form-item :label="t('devices.name')" :required="true"><n-input v-model:value="formNew.name" /></n-form-item>
        <n-form-item :label="t('devices.connection')" :required="true">
          <n-select :value="formNew.connectionId" :options="connectionOptions" @update:value="onConnectionChange(formNew, $event)" />
        </n-form-item>
        <n-form-item :label="t('groups.mode')">
          <div style="width:100%">
            <n-select v-model:value="formNew.mode" :options="modeOptionsFor(formNew.driver)" />
            <div v-if="formNew.driver && !supportsSubscribe(formNew.driver)" class="field-hint">{{ t('groups.subscribe_unsupported') }}</div>
          </div>
        </n-form-item>
        <n-form-item :label="t(formNew.mode === 'subscribe' ? 'groups.publish_interval' : 'devices.interval')" :required="formNew.mode !== 'subscribe'">
          <n-input-number v-model:value="formNew.intervalMs" :min="formNew.mode === 'subscribe' ? 0 : 100" />
        </n-form-item>
        <dynamic-config-form v-model="formNew.config!" :schema="schemaFor(formNew.driver)" />
        <n-form-item :label="t('devices.gateway')">
          <div class="ops-gateway-grid">
            <div 
              v-for="app in northApps" 
              :key="app.id" 
              class="ops-gateway-card"
              :class="{ active: isAppSelected(formNew, app.id) }"
            >
              <div class="gateway-card-header" @click="toggleAppSelection(formNew, app.id)">
                <span @click.stop>
                  <n-checkbox :checked="isAppSelected(formNew, app.id)" @update:checked="toggleAppSelection(formNew, app.id)" />
                </span>
                <div class="gateway-info">
                  <strong class="gateway-name">{{ app.name }}</strong>
                  <span class="gateway-type">{{ app.type }}</span>
                </div>
                <div class="gateway-status">
                  <span v-if="app.connected" class="ops-state live">{{ t('gw.state_online') }}</span>
                  <span v-else-if="app.running && app.lastError" class="ops-state err" :title="app.lastError">{{ t('gw.state_err') }}</span>
                  <span v-else-if="app.running" class="ops-state warn">{{ t('gw.state_starting') }}</span>
                  <span v-else class="ops-state dead">{{ t('gw.state_off') }}</span>
                </div>
              </div>
              
              <div v-if="isAppSelected(formNew, app.id)" class="gateway-card-body">
                <template v-if="bindingSchemaForApp(app.id).length">
                  <n-form label-placement="left" label-width="115" size="small">
                    <dynamic-config-form v-model="formNew.bindingConfigs[app.id]" :schema="bindingSchemaForApp(app.id)" />
                  </n-form>
                </template>
                <template v-else-if="app.type === 'jetlinks-mqtt'">
                  <div class="gateway-field-row">
                    <div class="field-label">{{ t('devices.product_id') }} *</div>
                    <n-input v-model:value="formNew.device!.productId" :placeholder="t('devices.product_id_placeholder')" size="small" />
                  </div>
                  <div class="gateway-field-row">
                    <div class="field-label">{{ t('devices.device_id') }} *</div>
                    <n-input v-model:value="formNew.device!.deviceId" :placeholder="t('devices.device_id_placeholder')" size="small" />
                  </div>
                </template>
              </div>
            </div>
            <div v-if="!northApps.length" class="empty-gateway">{{ t('empty.north_apps') }}</div>
          </div>
        </n-form-item>
        <n-p depth="3" class="ops-modal-note">{{ t('devices.tooltip') }}</n-p>
      </n-form>
    </n-modal>

    <!-- 编辑 -->
    <n-modal v-model:show="showEdit" class="ops-dialog" preset="dialog" :title="t('devices.edit_title')" :positive-text="t('devices.save')" :negative-text="t('devices.cancel')" @positive-click="onSaveEdit">
      <n-form v-if="editingId" :model="formEdit" label-placement="left" label-width="160" size="small">
        <n-form-item :label="t('devices.name')" :required="true"><n-input v-model:value="formEdit.name" /></n-form-item>
        <n-form-item :label="t('devices.desc')"><n-input v-model:value="formEdit.description" /></n-form-item>
        <n-form-item :label="t('devices.connection')" :required="true">
          <div style="width:100%">
            <n-select :value="formEdit.connectionId" :options="connectionOptions" @update:value="onConnectionChange(formEdit, $event)" />
            <div v-if="formEdit.driver && originalEditDriver && formEdit.driver !== originalEditDriver" class="field-warn">{{ t('groups.connection_driver_warn') }}</div>
          </div>
        </n-form-item>
        <n-form-item :label="t('groups.mode')">
          <div style="width:100%">
            <n-select v-model:value="formEdit.mode" :options="modeOptionsFor(formEdit.driver)" />
            <div v-if="formEdit.driver && !supportsSubscribe(formEdit.driver)" class="field-hint">{{ t('groups.subscribe_unsupported') }}</div>
          </div>
        </n-form-item>
        <n-form-item :label="t(formEdit.mode === 'subscribe' ? 'groups.publish_interval' : 'devices.interval')" :required="formEdit.mode !== 'subscribe'">
          <n-input-number v-model:value="formEdit.intervalMs" :min="formEdit.mode === 'subscribe' ? 0 : 100" />
        </n-form-item>
        <n-form-item :label="t('gw.enabled')"><n-switch v-model:value="formEdit.enabled" /></n-form-item>
        <dynamic-config-form v-model="formEdit.config!" :schema="schemaFor(formEdit.driver)" />
        <n-form-item :label="t('devices.gateway')">
          <div class="ops-gateway-grid">
            <div 
              v-for="app in northApps" 
              :key="app.id" 
              class="ops-gateway-card"
              :class="{ active: isAppSelected(formEdit, app.id) }"
            >
              <div class="gateway-card-header" @click="toggleAppSelection(formEdit, app.id)">
                <span @click.stop>
                  <n-checkbox :checked="isAppSelected(formEdit, app.id)" @update:checked="toggleAppSelection(formEdit, app.id)" />
                </span>
                <div class="gateway-info">
                  <strong class="gateway-name">{{ app.name }}</strong>
                  <span class="gateway-type">{{ app.type }}</span>
                </div>
                <div class="gateway-status">
                  <span v-if="app.connected" class="ops-state live">{{ t('gw.state_online') }}</span>
                  <span v-else-if="app.running && app.lastError" class="ops-state err" :title="app.lastError">{{ t('gw.state_err') }}</span>
                  <span v-else-if="app.running" class="ops-state warn">{{ t('gw.state_starting') }}</span>
                  <span v-else class="ops-state dead">{{ t('gw.state_off') }}</span>
                </div>
              </div>
              
              <div v-if="isAppSelected(formEdit, app.id)" class="gateway-card-body">
                <template v-if="bindingSchemaForApp(app.id).length">
                  <n-form label-placement="left" label-width="115" size="small">
                    <dynamic-config-form v-model="formEdit.bindingConfigs[app.id]" :schema="bindingSchemaForApp(app.id)" />
                  </n-form>
                </template>
                <template v-else-if="app.type === 'jetlinks-mqtt'">
                  <div class="gateway-field-row">
                    <div class="field-label">{{ t('devices.product_id') }} *</div>
                    <n-input v-model:value="formEdit.device!.productId" :placeholder="t('devices.product_id_placeholder')" size="small" />
                  </div>
                  <div class="gateway-field-row">
                    <div class="field-label">{{ t('devices.device_id') }} *</div>
                    <n-input v-model:value="formEdit.device!.deviceId" :placeholder="t('devices.device_id_placeholder')" size="small" />
                  </div>
                </template>
              </div>
            </div>
            <div v-if="!northApps.length" class="empty-gateway">{{ t('empty.north_apps') }}</div>
          </div>
        </n-form-item>
      </n-form>
    </n-modal>

    <!-- 从模板实例化 -->
    <n-modal v-model:show="showFromTemplate" class="ops-dialog" preset="dialog" :title="t('groups.from_template')" :positive-text="t('groups.apply_template')" :negative-text="t('devices.cancel')" :loading="tplLoading" @positive-click="onApplyTemplate">
      <n-form :model="formTpl" label-placement="left" label-width="150" size="small">
        <n-form-item :label="t('groups.template')" :required="true">
          <n-select :value="formTpl.templateId || null" :options="templateOptions" @update:value="onSelectTemplate" />
        </n-form-item>
        <n-form-item :label="t('devices.connection')" :required="true">
          <n-select v-model:value="formTpl.connectionId" :options="compatibleConnectionOptions" />
        </n-form-item>
        <n-form-item :label="t('devices.name')"><n-input v-model:value="formTpl.name" /></n-form-item>
        <n-form-item :label="t('groups.mode')">
          <div style="width:100%">
            <n-select v-model:value="formTpl.mode" :options="modeOptionsFor(selectedTemplate?.driver)" />
            <div v-if="selectedTemplate?.driver && !supportsSubscribe(selectedTemplate.driver)" class="field-hint">{{ t('groups.subscribe_unsupported') }}</div>
          </div>
        </n-form-item>
        <n-form-item :label="t(formTpl.mode === 'subscribe' ? 'groups.publish_interval' : 'devices.interval')">
          <n-input-number v-model:value="formTpl.intervalMs" :min="formTpl.mode === 'subscribe' ? 0 : 100" style="width:100%" />
        </n-form-item>
        <n-form-item :label="t('groups.address_offset')"><n-input-number v-model:value="formTpl.addressOffset" style="width:100%" /></n-form-item>
        <n-form-item :label="t('devices.product_id')"><n-input v-model:value="formTpl.productId" /></n-form-item>
        <n-form-item :label="t('devices.device_id')"><n-input v-model:value="formTpl.deviceId" /></n-form-item>
      </n-form>
    </n-modal>
  </div>
</template>

<style scoped>
.health-panel { margin-bottom: 12px; }.health-strip.compact { display: grid; grid-template-columns: repeat(4, 1fr); }.health-strip.compact > div { min-height: 96px; padding: 16px; border-right: 1px solid var(--line); }.health-strip.compact > div:last-child { border-right: 0; }.health-strip span, .health-strip small { display: block; color: var(--muted); font-size: 13px; }.health-strip strong { display: block; margin: 9px 0 8px; color: var(--text-strong); font: 650 28px/1 var(--mono); }.health-strip small b { color: var(--cyan); }
.field-hint { margin-top: 4px; font-size: 11px; color: var(--dim); }
.field-warn { margin-top: 4px; font-size: 11px; color: var(--amber); }
@media (max-width: 900px) { .health-strip.compact { grid-template-columns: repeat(2, 1fr); } }
@media (max-width: 620px) { .health-strip.compact { grid-template-columns: 1fr; }.ops-actions { flex-wrap: wrap; } }

.ops-gateway-grid { display: flex; flex-direction: column; gap: 8px; width: 100%; margin-top: 4px; }
.ops-gateway-card { border: 1px solid var(--line); border-radius: 6px; background: rgba(255, 255, 255, 0.01); transition: all 0.2s ease; overflow: hidden; }
.ops-gateway-card:hover { border-color: rgba(49, 197, 231, 0.25); background: rgba(255, 255, 255, 0.02); }
.ops-gateway-card.active { border-color: var(--cyan); background: rgba(49, 197, 231, 0.03); }
.gateway-card-header { display: flex; align-items: center; gap: 12px; padding: 10px 14px; cursor: pointer; user-select: none; }
.gateway-info { display: flex; flex-direction: column; gap: 1px; }
.gateway-name { font-size: 13.5px; color: var(--text); font-weight: 550; line-height: 1.2; }
.gateway-type { font-size: 11px; color: var(--muted); }
.gateway-status { margin-left: auto; }
.gateway-card-body { padding: 10px 14px 12px 38px; display: flex; flex-direction: column; gap: 8px; border-top: 1px dashed var(--line); background: rgba(0, 0, 0, 0.15); }
html[data-theme='light'] .gateway-card-body { background: rgba(0, 0, 0, 0.02); }
.gateway-field-row { display: flex; align-items: center; gap: 12px; }
.gateway-field-row .field-label { width: 110px; font-size: 12.5px; color: #93a7b3; flex-shrink: 0; }
html[data-theme='light'] .gateway-field-row .field-label { color: #64748b; }
.empty-gateway { padding: 16px; text-align: center; color: var(--muted); border: 1px dashed var(--line); border-radius: 6px; }
</style>
