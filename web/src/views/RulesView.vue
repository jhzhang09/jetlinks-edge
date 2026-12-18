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
  NSwitch,
  useDialog,
  useMessage,
  type DataTableColumns
} from 'naive-ui'
import {
  listRules,
  createRule,
  updateRule,
  deleteRule,
  testRule,
  listGroups,
  type EdgeRule,
  type RuleCondition,
  type RuleAction,
  type RuleTestResult,
  type Group
} from '@/api'
import { useI18n } from '@/i18n'

const { t } = useI18n()
const msg = useMessage()
const dialog = useDialog()

const rules = ref<EdgeRule[]>([])
const groups = ref<Group[]>([])
const loading = ref(false)

const OPERATORS = [
  { label: '> (gt)', value: 'gt' },
  { label: '>= (gte)', value: 'gte' },
  { label: '< (lt)', value: 'lt' },
  { label: '<= (lte)', value: 'lte' },
  { label: '== (eq)', value: 'eq' },
  { label: '!= (neq)', value: 'neq' },
  { label: 'bad_quality', value: 'bad_quality' }
]

const ACTION_TYPES = [
  { label: 'raise_alarm', value: 'raise_alarm' },
  { label: 'write_tag', value: 'write_tag' },
  { label: 'log', value: 'log' }
]

const SEVERITIES = [
  { label: 'critical', value: 'critical' },
  { label: 'warning', value: 'warning' },
  { label: 'info', value: 'info' }
]

const LOGIC_OPTIONS = [
  { label: 'AND', value: 'and' },
  { label: 'OR', value: 'or' }
]

interface EditableCondition {
  tagName: string
  operator: string
  thresholdText: string
}

interface EditableAction {
  type: string
  severity: string
  message: string
  targetGroupId: string
  targetTagName: string
  valueText: string
}

const showEditor = ref(false)
const editingId = ref('')
const saving = ref(false)
const form = ref({
  name: '',
  description: '',
  groupId: '',
  logic: 'and' as 'and' | 'or',
  durationMs: 0,
  cooldownMs: 5000,
  enabled: true,
  conditions: [] as EditableCondition[],
  actions: [] as EditableAction[]
})

const showTest = ref(false)
const testingRule = ref<EdgeRule | null>(null)
const testing = ref(false)
const testGroupId = ref('')
const testValuesJson = ref('{}')
const testResult = ref<RuleTestResult | null>(null)

const groupOptions = computed(() => [
  { label: t('monitor.all_groups'), value: '' },
  ...groups.value.map(g => ({ label: `${g.name} (${g.id.slice(0, 8)})`, value: g.id }))
])

function groupName(gid?: string) {
  if (!gid) return t('monitor.all_groups')
  return groups.value.find(g => g.id === gid)?.name || gid
}

function parseScalar(raw: string): any {
  const s = raw.trim()
  if (s === '') return undefined
  if (s === 'true') return true
  if (s === 'false') return false
  if (!isNaN(Number(s))) return Number(s)
  return s
}

async function refresh() {
  loading.value = true
  try {
    const [rList, gRes] = await Promise.all([listRules(), listGroups()])
    rules.value = rList || []
    groups.value = gRes.items || []
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  } finally {
    loading.value = false
  }
}

onMounted(refresh)

function newCond(): EditableCondition {
  return { tagName: '', operator: 'gt', thresholdText: '0' }
}

function newAction(): EditableAction {
  return { type: 'raise_alarm', severity: 'warning', message: '', targetGroupId: '', targetTagName: '', valueText: '' }
}

function openCreate() {
  editingId.value = ''
  form.value = {
    name: '',
    description: '',
    groupId: '',
    logic: 'and',
    durationMs: 0,
    cooldownMs: 5000,
    enabled: true,
    conditions: [newCond()],
    actions: [newAction()]
  }
  showEditor.value = true
}

function openEdit(r: EdgeRule) {
  editingId.value = r.id
  form.value = {
    name: r.name,
    description: r.description || '',
    groupId: r.groupId || '',
    logic: (r.logic === 'or' ? 'or' : 'and'),
    durationMs: r.durationMs || 0,
    cooldownMs: r.cooldownMs || 0,
    enabled: r.enabled,
    conditions: (r.conditions || []).map(c => ({
      tagName: c.tagName,
      operator: c.operator,
      thresholdText: c.threshold !== undefined && c.threshold !== null ? String(c.threshold) : ''
    })),
    actions: (r.actions || []).map(a => ({
      type: a.type || 'raise_alarm',
      severity: a.severity || 'warning',
      message: a.message || '',
      targetGroupId: a.targetGroupId || '',
      targetTagName: a.targetTagName || '',
      valueText: a.value !== undefined && a.value !== null ? String(a.value) : ''
    }))
  }
  showEditor.value = true
}

async function onSaveRule() {
  if (!form.value.name.trim()) {
    msg.warning(t('devices.required'))
    return false
  }
  const conditions: RuleCondition[] = form.value.conditions
    .filter(c => c.tagName.trim() !== '')
    .map(c => ({
      tagName: c.tagName.trim(),
      operator: c.operator,
      threshold: c.operator === 'bad_quality' ? undefined : parseScalar(c.thresholdText)
    }))
  const actions: RuleAction[] = form.value.actions.map(a => ({
    type: a.type,
    severity: a.type === 'raise_alarm' ? a.severity : undefined,
    message: a.message || undefined,
    targetGroupId: a.type === 'write_tag' ? (a.targetGroupId || undefined) : undefined,
    targetTagName: a.type === 'write_tag' ? (a.targetTagName.trim() || undefined) : undefined,
    value: a.type === 'write_tag' ? parseScalar(a.valueText) : undefined
  }))

  saving.value = true
  try {
    const payload: Partial<EdgeRule> = {
      name: form.value.name.trim(),
      description: form.value.description.trim(),
      groupId: form.value.groupId || '',
      logic: form.value.logic,
      durationMs: form.value.durationMs || 0,
      cooldownMs: form.value.cooldownMs || 0,
      enabled: form.value.enabled,
      conditions,
      actions
    }
    if (editingId.value) {
      await updateRule(editingId.value, payload)
    } else {
      await createRule(payload)
    }
    msg.success(t('devices.reloaded'))
    showEditor.value = false
    await refresh()
    return true
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.save_failed'))
    return false
  } finally {
    saving.value = false
  }
}

function onDeleteRule(r: EdgeRule) {
  dialog.warning({
    title: t('gw.action_del'),
    content: t('gw.delete_confirm'),
    positiveText: 'OK',
    negativeText: 'Cancel',
    onPositiveClick: async () => {
      try {
        await deleteRule(r.id)
        msg.success(t('devices.removed'))
        await refresh()
      } catch (err: any) {
        msg.error(err?.response?.data?.error || err?.message || t('common.delete_failed'))
      }
    }
  })
}

function openTestModal(r: EdgeRule) {
  testingRule.value = r
  testGroupId.value = r.groupId || ''
  testValuesJson.value = '{}'
  testResult.value = null
  showTest.value = true
}

async function runDryTest() {
  if (!testingRule.value) return
  let values: Record<string, any> = {}
  const raw = testValuesJson.value.trim()
  if (raw) {
    try {
      values = JSON.parse(raw)
    } catch (err: any) {
      msg.error(`JSON invalid: ${err?.message || ''}`)
      return
    }
  }
  testing.value = true
  try {
    testResult.value = await testRule(testingRule.value.id, {
      groupId: testGroupId.value || undefined,
      values
    })
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  } finally {
    testing.value = false
  }
}

const columns: DataTableColumns<EdgeRule> = [
  { title: t('rules.name'), key: 'name', minWidth: 160, render: r => h('strong', { style: 'color: var(--text-strong);' }, r.name) },
  { title: t('rules.group'), key: 'groupId', width: 150, render: r => h('span', { class: 'ops-tag cyan' }, groupName(r.groupId)) },
  { title: t('rules.logic'), key: 'logic', width: 80, render: r => h('span', { class: 'ops-tag amber' }, (r.logic || 'and').toUpperCase()) },
  { title: t('rules.conditions'), key: 'conditions', width: 100, render: r => h('code', { class: 'ops-mono' }, String(r.conditions?.length || 0)) },
  { title: t('rules.actions'), key: 'actions', width: 90, render: r => h('code', { class: 'ops-mono' }, String(r.actions?.length || 0)) },
  {
    title: 'Duration / Cooldown',
    key: 'timing',
    width: 150,
    render: r => h('code', { class: 'ops-mono', style: 'font-size: 12px;' }, `${r.durationMs || 0}ms / ${r.cooldownMs || 0}ms`)
  },
  {
    title: t('rules.enabled'),
    key: 'enabled',
    width: 90,
    render: r => h('span', { class: `ops-state ${r.enabled ? 'live' : 'dead'}` }, t(r.enabled ? 'devices.status_live' : 'devices.status_off'))
  },
  {
    title: t('dash.col_actions'),
    key: 'action',
    width: 240,
    render: r => h(NSpace, { size: 6, wrap: false }, () => [
      h(NButton, { class: 'ops-mini-button', size: 'small', type: 'info', onClick: () => openTestModal(r) }, () => t('rules.test')),
      h(NButton, { class: 'ops-mini-button', size: 'small', onClick: () => openEdit(r) }, () => t('devices.action_edit')),
      h(NButton, { class: 'ops-mini-button', size: 'small', type: 'error', onClick: () => onDeleteRule(r) }, () => t('gw.action_del'))
    ])
  }
]
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <h1 class="ops-title">{{ t('rules.title') }}</h1>
        <p class="ops-subtitle">{{ t('rules.subtitle') }}</p>
      </div>
      <div class="ops-actions">
        <button class="ops-button primary" @click="openCreate">{{ t('rules.create') }}</button>
        <button class="ops-button" @click="refresh">{{ t('devices.refresh') }}</button>
      </div>
    </div>

    <div class="ops-table-card">
      <n-data-table :columns="columns" :data="rules" :loading="loading" :bordered="false" :pagination="false" size="small" :scroll-x="1080">
        <template #empty>
          <div class="ops-empty">{{ t('rules.empty') }}</div>
        </template>
      </n-data-table>
    </div>

    <!-- 新建/编辑规则 -->
    <n-modal v-model:show="showEditor" class="ops-dialog ops-dialog-wide" preset="dialog" :title="t(editingId ? 'rules.edit' : 'rules.create')" :positive-text="t('conn.save')" :negative-text="t('conn.cancel')" :loading="saving" @positive-click="onSaveRule">
      <n-form label-placement="left" label-width="170" size="small">
        <n-form-item :label="t('rules.name')" :required="true"><n-input v-model:value="form.name" /></n-form-item>
        <n-form-item :label="t('tpl.desc')"><n-input v-model:value="form.description" /></n-form-item>
        <n-form-item :label="t('rules.group')"><n-select v-model:value="form.groupId" :options="groupOptions" /></n-form-item>
        <n-form-item :label="t('rules.logic')"><n-select v-model:value="form.logic" :options="LOGIC_OPTIONS" /></n-form-item>
        <n-form-item :label="t('rules.duration_ms')"><n-input-number v-model:value="form.durationMs" :min="0" style="width:100%" /></n-form-item>
        <n-form-item :label="t('rules.cooldown_ms')"><n-input-number v-model:value="form.cooldownMs" :min="0" style="width:100%" /></n-form-item>
        <n-form-item :label="t('rules.enabled')"><n-switch v-model:value="form.enabled" /></n-form-item>
      </n-form>

      <div style="display: flex; align-items: center; justify-content: space-between; margin: 10px 0;">
        <strong>{{ t('rules.conditions') }} ({{ form.conditions.length }})</strong>
        <n-button size="small" @click="form.conditions.push(newCond())">{{ t('rules.add_cond') }}</n-button>
      </div>
      <div v-for="(c, idx) in form.conditions" :key="idx" class="ops-rule-row" style="grid-template-columns: 1.4fr 1fr 1fr auto;">
        <n-input v-model:value="c.tagName" size="small" placeholder="Tag Name (e.g. temperature)" />
        <n-select v-model:value="c.operator" size="small" :options="OPERATORS" />
        <n-input v-model:value="c.thresholdText" size="small" :disabled="c.operator === 'bad_quality'" placeholder="Threshold" />
        <n-button size="small" type="error" @click="form.conditions.splice(idx, 1)">×</n-button>
      </div>

      <div style="display: flex; align-items: center; justify-content: space-between; margin: 12px 0 8px;">
        <strong>{{ t('rules.actions') }} ({{ form.actions.length }})</strong>
        <n-button size="small" @click="form.actions.push(newAction())">{{ t('rules.add_action') }}</n-button>
      </div>
      <div v-for="(a, idx) in form.actions" :key="idx" class="ops-rule-row" style="grid-template-columns: 1fr 2fr auto;">
        <n-select v-model:value="a.type" size="small" :options="ACTION_TYPES" />
        <div v-if="a.type === 'raise_alarm'" style="display: flex; gap: 6px;">
          <n-select v-model:value="a.severity" size="small" :options="SEVERITIES" style="width: 120px;" />
          <n-input v-model:value="a.message" size="small" placeholder="Alarm message" />
        </div>
        <div v-else-if="a.type === 'write_tag'" style="display: flex; gap: 6px;">
          <n-select v-model:value="a.targetGroupId" size="small" :options="groupOptions" style="width: 150px;" />
          <n-input v-model:value="a.targetTagName" size="small" placeholder="Target Tag Name" />
          <n-input v-model:value="a.valueText" size="small" placeholder="Value" style="width: 90px;" />
        </div>
        <div v-else>
          <n-input v-model:value="a.message" size="small" placeholder="Log message" />
        </div>
        <n-button size="small" type="error" @click="form.actions.splice(idx, 1)">×</n-button>
      </div>
    </n-modal>

    <!-- 规则试运行弹窗 -->
    <n-modal v-model:show="showTest" class="ops-dialog ops-dialog-wide" preset="dialog" :title="`${t('rules.test_title')}: ${testingRule?.name || ''}`">
      <n-form label-placement="top" size="small">
        <n-form-item :label="t('monitor.group_filter')">
          <n-select v-model:value="testGroupId" :options="groupOptions" />
        </n-form-item>
        <n-form-item :label="t('rules.test_values')">
          <n-input v-model:value="testValuesJson" type="textarea" :rows="4" placeholder='{"temperature": 92.5}' />
        </n-form-item>
      </n-form>
      <div style="margin-bottom: 12px;">
        <n-button size="small" type="primary" :loading="testing" @click="runDryTest">{{ t('rules.test_run') }}</n-button>
      </div>
      <div v-if="testResult" class="ops-panel" style="padding: 12px;">
        <div style="margin-bottom: 10px;">
          <span :class="`ops-state ${testResult.matched ? 'live' : 'warn'}`">
            {{ t(testResult.matched ? 'rules.test_matched' : 'rules.test_not_matched') }}
          </span>
        </div>
        <table class="ops-table">
          <thead>
            <tr>
              <th>TAG</th>
              <th>OP</th>
              <th>THRESHOLD</th>
              <th>ACTUAL</th>
              <th>QUALITY</th>
              <th>RESULT</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(c, idx) in testResult.conditions || []" :key="idx">
              <td><strong>{{ c.tagName }}</strong></td>
              <td><code>{{ c.operator }}</code></td>
              <td><code>{{ c.threshold ?? '—' }}</code></td>
              <td><code>{{ c.actual ?? '—' }}</code></td>
              <td>{{ c.quality || '—' }}</td>
              <td><span :class="`ops-state ${c.matched ? 'live' : 'dead'}`">{{ c.matched ? 'PASS' : 'MISS' }}</span></td>
            </tr>
          </tbody>
        </table>
      </div>
    </n-modal>
  </div>
</template>
