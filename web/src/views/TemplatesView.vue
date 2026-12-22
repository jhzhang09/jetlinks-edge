<script setup lang="ts">
import { computed, h, onMounted, ref } from 'vue'
import {
  NButton,
  NDataTable,
  NForm,
  NFormItem,
  NInput,
  NInputNumber,
  NModal,
  NSelect,
  NSpace,
  useDialog,
  useMessage,
  type DataTableColumns
} from 'naive-ui'
import {
  listTemplates,
  createTemplate,
  updateTemplate,
  deleteTemplate,
  applyTemplate,
  listDriverExtensions,
  listConnections,
  type DeviceTemplate,
  type TemplateTag,
  type ExtensionDescriptor,
  type Connection
} from '@/api'
import { useI18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import { apiErrorMessage } from '@/utils/error'

const { t } = useI18n()
const auth = useAuthStore()
const msg = useMessage()
const dialog = useDialog()

const templates = ref<DeviceTemplate[]>([])
const extensions = ref<ExtensionDescriptor[]>([])
const connections = ref<Connection[]>([])
const loading = ref(false)

const TYPES = ['bool', 'int16', 'uint16', 'int32', 'uint32', 'int64', 'uint64', 'float32', 'float64', 'string', 'bytes']
const BYTE_ORDERS = ['AB', 'BA', 'ABCD', 'BADC', 'CDAB', 'DCBA', 'ABCDEFGH', 'HGFEDCBA', 'GHEFCDAB', 'BADCFEHG']

interface EditableTemplateTag {
  name: string
  address: string
  nodeId?: string
  type: string
  access: 'ro' | 'wo' | 'rw'
  decimal: number
  bias: number
  byteOrder: string
  extra?: Partial<TemplateTag>
}

const showEditor = ref(false)
const editingId = ref('')
const saving = ref(false)
const form = ref({
  name: '',
  driver: 'modbus-tcp',
  description: '',
  groupConfigText: '{}',
  tags: [] as EditableTemplateTag[]
})

const showApply = ref(false)
const applyingTpl = ref<DeviceTemplate | null>(null)
const applying = ref(false)
const applyForm = ref({
  connectionId: '',
  name: '',
  mode: 'poll' as 'poll' | 'subscribe',
  intervalMs: 1000,
  addressOffset: 0,
  productId: '',
  deviceId: ''
})

function supportsSubscribe(driver?: string): boolean {
  if (!driver) return false
  return extensions.value.find(e => e.type === driver)?.capabilities?.includes('subscribe') ?? false
}

const applyModeOptions = computed(() => [
  { label: t('groups.mode_poll'), value: 'poll' },
  { label: t('groups.mode_subscribe'), value: 'subscribe', disabled: !supportsSubscribe(applyingTpl.value?.driver) }
])

const driverOptions = computed(() => extensions.value.map(e => ({ label: `${e.name} (${e.type})`, value: e.type })))
const compatibleConnections = computed(() => {
  const drv = applyingTpl.value?.driver
  return connections.value
    .filter(c => !drv || c.driver === drv)
    .map(c => ({ label: `${c.name} (${c.driver})`, value: c.id }))
})

async function refresh() {
  loading.value = true
  try {
    const [tpls, exts, conns] = await Promise.all([
      listTemplates(),
      listDriverExtensions(),
      listConnections()
    ])
    templates.value = tpls || []
    extensions.value = exts.items || []
    connections.value = conns.items || []
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  } finally {
    loading.value = false
  }
}

onMounted(refresh)

function newEmptyTag(): EditableTemplateTag {
  return {
    name: '',
    address: '40001',
    nodeId: '',
    type: 'int16',
    access: 'ro',
    decimal: 1,
    bias: 0,
    byteOrder: 'AB'
  }
}

function openCreate() {
  editingId.value = ''
  form.value = {
    name: '',
    driver: extensions.value[0]?.type || 'modbus-tcp',
    description: '',
    groupConfigText: '{}',
    tags: [newEmptyTag()]
  }
  showEditor.value = true
}

function openEdit(tpl: DeviceTemplate) {
  editingId.value = tpl.id
  form.value = {
    name: tpl.name,
    driver: tpl.driver,
    description: tpl.description || '',
    groupConfigText: JSON.stringify(tpl.groupConfig || {}, null, 2),
    tags: (tpl.tags || []).map(tag => ({
      name: tag.name,
      address: tag.address || '',
      nodeId: String(tag.config?.nodeId || ''),
      type: tag.type || 'int16',
      access: tag.access || 'ro',
      decimal: tag.decimal ?? 1,
      bias: tag.bias ?? 0,
      byteOrder: tag.byteOrder || 'AB',
      extra: {
        bit: tag.bit,
        precision: tag.precision,
        deadband: tag.deadband,
        reportOnChange: tag.reportOnChange,
        minReportIntervalMs: tag.minReportIntervalMs,
        valueMap: tag.valueMap ? { ...tag.valueMap } : undefined,
        description: tag.description,
        config: tag.config ? { ...tag.config } : undefined
      }
    }))
  }
  showEditor.value = true
}

function addTagRow() {
  form.value.tags.push(newEmptyTag())
}

function removeTagRow(idx: number) {
  form.value.tags.splice(idx, 1)
}

async function onSaveTemplate() {
  if (!form.value.name.trim() || !form.value.driver) {
    msg.warning(t('devices.required'))
    return false
  }
  let groupConfig: Record<string, any> = {}
  try {
    const raw = form.value.groupConfigText.trim()
    groupConfig = raw ? JSON.parse(raw) : {}
  } catch (err: any) {
    msg.error(`Group Config JSON invalid: ${err?.message || ''}`)
    return false
  }

  const tags: TemplateTag[] = form.value.tags
    .filter(row => row.name.trim() !== '')
    .map(row => {
      const cfg: Record<string, any> = { ...(row.extra?.config || {}) }
      if (form.value.driver === 'opc-ua' && row.nodeId) {
        cfg.nodeId = row.nodeId.trim()
      } else if (row.address) {
        cfg.address = row.address.trim()
      }
      if (row.byteOrder) cfg.byteOrder = row.byteOrder
      return {
        ...(row.extra || {}),
        name: row.name.trim(),
        address: row.address.trim(),
        type: row.type,
        access: row.access,
        decimal: row.decimal,
        bias: row.bias,
        byteOrder: row.byteOrder,
        config: cfg
      }
    })

  saving.value = true
  try {
    const payload: Partial<DeviceTemplate> = {
      name: form.value.name.trim(),
      driver: form.value.driver,
      description: form.value.description.trim(),
      groupConfig,
      tags
    }
    if (editingId.value) {
      await updateTemplate(editingId.value, payload)
    } else {
      await createTemplate(payload)
    }
    msg.success(t('tpl.saved'))
    showEditor.value = false
    await refresh()
    return true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.save_failed')))
    return false
  } finally {
    saving.value = false
  }
}

function onDeleteTemplate(tpl: DeviceTemplate) {
  dialog.warning({
    title: t('tpl.delete'),
    content: t('common.delete_confirm_named').replace('{name}', tpl.name),
    positiveText: t('tags.confirm'),
    negativeText: t('conn.cancel'),
    onPositiveClick: async () => {
      try {
        await deleteTemplate(tpl.id)
        msg.success(t('devices.removed'))
        await refresh()
      } catch (err: any) {
        msg.error(apiErrorMessage(err, t('common.delete_failed')))
      }
    }
  })
}

function openApply(tpl: DeviceTemplate) {
  applyingTpl.value = tpl
  const compat = connections.value.find(c => c.driver === tpl.driver)
  applyForm.value = {
    connectionId: compat?.id || '',
    name: `${tpl.name}-1`,
    mode: 'poll',
    intervalMs: 1000,
    addressOffset: 0,
    productId: '',
    deviceId: ''
  }
  showApply.value = true
}

async function onApplyConfirm() {
  if (!applyingTpl.value || !applyForm.value.connectionId) {
    msg.warning(t('devices.required'))
    return false
  }
  const isPoll = applyForm.value.mode !== 'subscribe'
  if (isPoll && (applyForm.value.intervalMs === undefined || applyForm.value.intervalMs === null || applyForm.value.intervalMs < 100)) {
    msg.warning(t('tpl.interval_ms') + ' ' + t('gw.required_field'))
    return false
  }
  applying.value = true
  try {
    await applyTemplate(applyingTpl.value.id, {
      connectionId: applyForm.value.connectionId,
      name: applyForm.value.name || undefined,
      mode: applyForm.value.mode,
      intervalMs: applyForm.value.intervalMs ?? 0,
      addressOffset: applyForm.value.addressOffset || 0,
      device: applyForm.value.productId || applyForm.value.deviceId ? {
        productId: applyForm.value.productId,
        deviceId: applyForm.value.deviceId
      } : undefined
    })
    msg.success(t('tpl.apply_success'))
    showApply.value = false
    return true
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.create_failed')))
    return false
  } finally {
    applying.value = false
  }
}

const columns = computed<DataTableColumns<DeviceTemplate>>(() => [
  { title: 'ID', key: 'id', width: 130, render: r => h('code', { class: 'ops-mono', style: 'color: var(--amber); font-size: 11px;' }, r.id.slice(0, 12) + '…') },
  { title: t('tpl.name'), key: 'name', minWidth: 160, render: r => h('strong', { style: 'color: var(--text-strong);' }, r.name) },
  { title: t('tpl.driver'), key: 'driver', width: 130, render: r => h('span', { class: 'ops-tag cyan' }, r.driver) },
  { title: t('tpl.tags_count'), key: 'tags', width: 100, render: r => h('code', { class: 'ops-mono' }, String(r.tags?.length || 0)) },
  { title: t('tpl.desc'), key: 'description', minWidth: 180, ellipsis: { tooltip: true } },
  ...(auth.isAdmin ? [{
    title: t('dash.col_actions'),
    key: 'action',
    width: 260,
    render: (r: DeviceTemplate) => h(NSpace, { size: 6, wrap: false }, () => [
      h(NButton, { class: 'ops-mini-button', size: 'small', type: 'primary', onClick: () => openApply(r) }, () => t('tpl.apply')),
      h(NButton, { class: 'ops-mini-button', size: 'small', onClick: () => openEdit(r) }, () => t('devices.action_edit')),
      h(NButton, { class: 'ops-mini-button', size: 'small', type: 'error', onClick: () => onDeleteTemplate(r) }, () => t('tpl.delete'))
    ])
  }] : [])
])
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <h1 class="ops-title">{{ t('tpl.title') }}</h1>
        <p class="ops-subtitle">{{ t('tpl.subtitle') }}</p>
      </div>
      <div class="ops-actions">
        <button v-if="auth.isAdmin" class="ops-button primary" @click="openCreate">{{ t('tpl.create') }}</button>
        <button class="ops-button" @click="refresh">{{ t('devices.refresh') }}</button>
      </div>
    </div>

    <div class="ops-table-card">
      <n-data-table :columns="columns" :data="templates" :loading="loading" :bordered="false" :pagination="templates.length > 20 ? { pageSize: 20 } : false" size="small" :scroll-x="980">
        <template #empty>
          <div class="ops-empty">{{ t('tpl.empty') }}</div>
        </template>
      </n-data-table>
    </div>

    <!-- 新建/编辑模板 -->
    <n-modal v-model:show="showEditor" class="ops-dialog ops-dialog-wide" preset="dialog" :title="t(editingId ? 'tpl.edit' : 'tpl.create')" :positive-text="t('conn.save')" :negative-text="t('conn.cancel')" :loading="saving" @positive-click="onSaveTemplate">
      <n-form label-placement="left" label-width="160" size="small">
        <n-form-item :label="t('tpl.name')" :required="true"><n-input v-model:value="form.name" /></n-form-item>
        <n-form-item :label="t('tpl.driver')" :required="true"><n-select v-model:value="form.driver" :options="driverOptions" /></n-form-item>
        <n-form-item :label="t('tpl.desc')"><n-input v-model:value="form.description" /></n-form-item>
        <n-form-item :label="t('tpl.group_config')"><n-input v-model:value="form.groupConfigText" type="textarea" :rows="2" /></n-form-item>
      </n-form>

      <div style="display: flex; align-items: center; justify-content: space-between; margin: 10px 0 4px;">
        <strong>{{ t('tpl.tags_json') }} ({{ form.tags.length }})</strong>
        <n-button size="small" @click="addTagRow">{{ t('tpl.add_tag') }}</n-button>
      </div>
      <div class="ops-modal-note" style="margin-bottom: 8px;">{{ t('tpl.tags_keep_note') }}</div>
      <div style="max-height: 280px; overflow: auto;">
        <div v-for="(row, idx) in form.tags" :key="idx" class="ops-rule-row" style="grid-template-columns: 1.2fr 1.2fr 0.9fr 0.7fr 0.7fr 0.9fr auto;">
          <n-input v-model:value="row.name" size="small" :placeholder="t('tags.tag_name')" />
          <n-input v-if="form.driver === 'opc-ua'" v-model:value="row.nodeId" size="small" placeholder="ns=2;s=..." />
          <n-input v-else v-model:value="row.address" size="small" placeholder="40001" />
          <n-select v-model:value="row.type" size="small" :options="TYPES.map(x => ({ label: x, value: x }))" />
          <n-select v-model:value="row.access" size="small" :options="['ro','rw','wo'].map(x => ({ label: x, value: x }))" />
          <n-input-number v-model:value="row.decimal" size="small" :step="0.1" :placeholder="t('tags.decimal')" />
          <n-select v-model:value="row.byteOrder" size="small" :options="BYTE_ORDERS.map(x => ({ label: x, value: x }))" />
          <n-button size="small" type="error" @click="removeTagRow(idx)">×</n-button>
        </div>
      </div>
    </n-modal>

    <!-- 实例化部署到采集组 -->
    <n-modal v-model:show="showApply" class="ops-dialog" preset="dialog" :title="`${t('tpl.apply')}: ${applyingTpl?.name || ''}`" :positive-text="t('tpl.apply')" :negative-text="t('conn.cancel')" :loading="applying" @positive-click="onApplyConfirm">
      <n-form :model="applyForm" label-placement="left" label-width="150" size="small">
        <n-form-item :label="t('tpl.target_conn')" :required="true">
          <n-select v-model:value="applyForm.connectionId" :options="compatibleConnections" />
        </n-form-item>
        <n-form-item :label="t('tpl.group_name')"><n-input v-model:value="applyForm.name" /></n-form-item>
        <n-form-item :label="t('groups.mode')">
          <div style="width: 100%;">
            <n-select v-model:value="applyForm.mode" :options="applyModeOptions" />
            <div v-if="applyingTpl?.driver && !supportsSubscribe(applyingTpl.driver)" style="margin-top: 4px; font-size: 11px; color: var(--dim);">{{ t('groups.subscribe_unsupported') }}</div>
          </div>
        </n-form-item>
        <n-form-item :label="t(applyForm.mode === 'subscribe' ? 'groups.publish_interval' : 'tpl.interval_ms')">
          <n-input-number v-model:value="applyForm.intervalMs" :min="applyForm.mode === 'subscribe' ? 0 : 100" style="width:100%" />
        </n-form-item>
        <n-form-item :label="t('tpl.address_offset')"><n-input-number v-model:value="applyForm.addressOffset" style="width:100%" /></n-form-item>
        <n-form-item :label="t('devices.product_id')"><n-input v-model:value="applyForm.productId" /></n-form-item>
        <n-form-item :label="t('devices.device_id')"><n-input v-model:value="applyForm.deviceId" /></n-form-item>
      </n-form>
    </n-modal>
  </div>
</template>
