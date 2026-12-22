<script setup lang="ts">
import { computed, h, onMounted, ref, watch } from 'vue'
import {
  NAutoComplete,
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
  listRuleRuntimes,
  createRule,
  updateRule,
  deleteRule,
  testRule,
  listGroups,
  listTags,
  type EdgeRule,
  type RuleCondition,
  type RuleAction,
  type RuleTestResult,
  type RuleRuntimeSnapshot,
  type Group,
  type Tag
} from '@/api'
import { useI18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import { apiErrorMessage } from '@/utils/error'
import { formatGoDateTime } from '@/utils/time'

const { t } = useI18n()
const auth = useAuthStore()
const msg = useMessage()
const dialog = useDialog()

const rules = ref<EdgeRule[]>([])
const runtimes = ref<RuleRuntimeSnapshot[]>([])
const groups = ref<Group[]>([])
const groupTagsMap = ref<Record<string, Tag[]>>({})
const loading = ref(false)

const OPERATORS = computed(() => [
  { label: '> (gt)', value: 'gt' },
  { label: '>= (gte)', value: 'gte' },
  { label: '< (lt)', value: 'lt' },
  { label: '<= (lte)', value: 'lte' },
  { label: '== (eq)', value: 'eq' },
  { label: '!= (neq)', value: 'neq' },
  { label: t('rules.op_between'), value: 'between' },
  { label: t('rules.op_outside'), value: 'outside' },
  { label: t('rules.op_contains'), value: 'contains' },
  { label: t('rules.op_changed'), value: 'changed' },
  { label: t('rules.op_delta_gt'), value: 'delta_gt' },
  { label: t('rules.op_bad_quality'), value: 'bad_quality' }
])

const ACTION_TYPES = computed(() => [
  { label: t('rules.action_raise_alarm'), value: 'raise_alarm' },
  { label: t('rules.action_write_tag'), value: 'write_tag' },
  { label: t('rules.action_emit_event'), value: 'emit_event' },
  { label: t('rules.action_log'), value: 'log' }
])

const SEVERITIES = computed(() => [
  { label: t('severity.critical'), value: 'critical' },
  { label: t('severity.warning'), value: 'warning' },
  { label: t('severity.info'), value: 'info' }
])

const LOGIC_OPTIONS = computed(() => [
  { label: 'AND', value: 'and' },
  { label: 'OR', value: 'or' }
])

interface EditableCondition {
  tagName: string
  operator: string
  thresholdText: string
}

interface EditableAction {
  type: string
  severity: string
  eventId: string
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
const testPrevValuesJson = ref('')
const testResult = ref<RuleTestResult | null>(null)

const groupOptions = computed(() => [
  { label: t('monitor.all_groups'), value: '' },
  ...groups.value.map(g => ({ label: `${g.name} (${g.id.slice(0, 8)})`, value: g.id }))
])

const targetGroupOptions = computed(() =>
  groups.value.map(g => ({ label: `${g.name} (${g.id.slice(0, 8)})`, value: g.id }))
)

async function ensureGroupTags(gid?: string) {
  if (!gid || groupTagsMap.value[gid]) return
  try {
    const res = await listTags(gid)
    groupTagsMap.value = { ...groupTagsMap.value, [gid]: res.items || [] }
  } catch {
    groupTagsMap.value = { ...groupTagsMap.value, [gid]: [] }
  }
}

function tagOptionsForGroup(gid: string | undefined, query: string) {
  const tags = gid ? (groupTagsMap.value[gid] || []) : []
  const q = (query || '').trim().toLowerCase()
  return tags
    .filter(tg => !q || tg.name.toLowerCase().includes(q))
    .slice(0, 30)
    .map(tg => ({ label: tg.name, value: tg.name }))
}

watch(() => form.value.groupId, gid => {
  if (gid) void ensureGroupTags(gid)
})

watch(() => form.value.actions.map(a => a.targetGroupId), gids => {
  for (const gid of gids) {
    if (gid) void ensureGroupTags(gid)
  }
})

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
    const [rList, gRes, rtRes] = await Promise.all([
      listRules(),
      listGroups(),
      listRuleRuntimes().catch(() => ({ items: [], triggeredTotal: 0 }))
    ])
    rules.value = rList || []
    groups.value = gRes.items || []
    runtimes.value = rtRes.items || []
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  } finally {
    loading.value = false
  }
}

onMounted(refresh)

function newCond(): EditableCondition {
  return { tagName: '', operator: 'gt', thresholdText: '0' }
}

function newAction(): EditableAction {
  return { type: 'raise_alarm', severity: 'warning', eventId: '', message: '', targetGroupId: '', targetTagName: '', valueText: '' }
}

function isThresholdDisabled(op: string): boolean {
  return op === 'bad_quality' || op === 'changed'
}

function thresholdPlaceholder(op: string): string {
  if (op === 'between' || op === 'outside') return t('rules.placeholder_range')
  if (op === 'contains') return t('rules.placeholder_contains')
  if (op === 'delta_gt') return t('rules.placeholder_delta')
  return t('rules.placeholder_threshold')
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
      thresholdText: Array.isArray(c.threshold)
        ? c.threshold.join(',')
        : c.threshold !== undefined && c.threshold !== null ? String(c.threshold) : ''
    })),
    actions: (r.actions || []).map(a => ({
      type: a.type || 'raise_alarm',
      severity: a.severity || 'warning',
      eventId: a.eventId || '',
      message: a.message || '',
      targetGroupId: a.targetGroupId || '',
      targetTagName: a.targetTagName || '',
      valueText: a.value !== undefined && a.value !== null ? String(a.value) : ''
    }))
  }
  if (r.groupId) void ensureGroupTags(r.groupId)
  for (const a of r.actions || []) {
    if (a.targetGroupId) void ensureGroupTags(a.targetGroupId)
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
      threshold: isThresholdDisabled(c.operator)
        ? undefined
        : (c.operator === 'between' || c.operator === 'outside' || c.operator === 'contains')
          ? c.thresholdText.trim()
          : parseScalar(c.thresholdText)
    }))
  if (!conditions.length) {
    msg.warning(t('rules.cond_required'))
    return false
  }
  if (!form.value.actions.length) {
    msg.warning(t('rules.action_required'))
    return false
  }
  for (const a of form.value.actions) {
    if (a.type === 'write_tag') {
      if (!a.targetGroupId || !a.targetTagName.trim() || a.valueText.trim() === '') {
        msg.warning(t('rules.write_target_required'))
        return false
      }
    }
  }
  const actions: RuleAction[] = form.value.actions.map(a => ({
    type: a.type,
    severity: a.type === 'raise_alarm' ? a.severity : undefined,
    eventId: a.type === 'emit_event' ? (a.eventId.trim() || 'rule-event') : undefined,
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
    msg.success(t('rules.saved'))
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

function onDeleteRule(r: EdgeRule) {
  dialog.warning({
    title: t('gw.action_del'),
    content: t('common.delete_confirm_named').replace('{name}', r.name),
    positiveText: t('tags.confirm'),
    negativeText: t('conn.cancel'),
    onPositiveClick: async () => {
      try {
        await deleteRule(r.id)
        msg.success(t('devices.removed'))
        await refresh()
      } catch (err: any) {
        msg.error(apiErrorMessage(err, t('common.delete_failed')))
      }
    }
  })
}

function openTestModal(r: EdgeRule) {
  testingRule.value = r
  testGroupId.value = r.groupId || ''
  testValuesJson.value = '{}'
  testPrevValuesJson.value = ''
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
  let prevValues: Record<string, any> | undefined
  const rawPrev = testPrevValuesJson.value.trim()
  if (rawPrev) {
    try {
      prevValues = JSON.parse(rawPrev)
    } catch (err: any) {
      msg.error(`prevValues JSON invalid: ${err?.message || ''}`)
      return
    }
  }
  testing.value = true
  try {
    testResult.value = await testRule(testingRule.value.id, {
      groupId: testGroupId.value || undefined,
      values,
      prevValues
    })
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.load_failed')))
  } finally {
    testing.value = false
  }
}

function runtimeSummaryFor(ruleId: string) {
  const list = runtimes.value.filter(rt => rt.ruleId === ruleId)
  if (!list.length) return { activeAlarm: false, pending: false, triggers: 0, lastFired: '' }
  let activeAlarm = false
  let pending = false
  let triggers = 0
  let lastFired = ''
  for (const rt of list) {
    if (rt.activeAlarm) activeAlarm = true
    if (rt.pendingSince) pending = true
    triggers += rt.triggerCount || 0
    if (rt.lastFired && (!lastFired || rt.lastFired > lastFired)) lastFired = rt.lastFired
  }
  return { activeAlarm, pending, triggers, lastFired }
}

const columns = computed<DataTableColumns<EdgeRule>>(() => [
  { title: t('rules.name'), key: 'name', minWidth: 160, render: r => h('strong', { style: 'color: var(--text-strong);' }, r.name) },
  { title: t('rules.group'), key: 'groupId', width: 140, render: r => h('span', { class: 'ops-tag cyan' }, groupName(r.groupId)) },
  { title: t('rules.logic'), key: 'logic', width: 72, render: r => h('span', { class: 'ops-tag amber' }, (r.logic || 'and').toUpperCase()) },
  { title: t('rules.conditions'), key: 'conditions', width: 84, render: r => h('code', { class: 'ops-mono' }, String(r.conditions?.length || 0)) },
  { title: t('rules.actions'), key: 'actions', width: 84, render: r => h('code', { class: 'ops-mono' }, String(r.actions?.length || 0)) },
  {
    title: t('rules.timing'),
    key: 'timing',
    width: 140,
    render: r => h('code', { class: 'ops-mono', style: 'font-size: 12px;' }, `${r.durationMs || 0}ms / ${r.cooldownMs || 0}ms`)
  },
  {
    title: t('rules.col_runtime'),
    key: 'runtime',
    width: 190,
    render: r => {
      const s = runtimeSummaryFor(r.id)
      const badgeCls = s.activeAlarm ? 'err' : s.pending ? 'warn' : 'live'
      const badgeText = s.activeAlarm ? t('rules.runtime_alarm') : s.pending ? t('rules.runtime_pending') : t('rules.runtime_idle')
      const children: any[] = [
        h('span', { class: `ops-state ${badgeCls}` }, badgeText),
        h('small', { style: 'color:var(--muted);margin-left:6px;font-family:var(--mono);' }, t('rules.runtime_triggers').replace('{count}', String(s.triggers)))
      ]
      if (s.lastFired) {
        children.push(h('div', { style: 'color:var(--dim);font-size:11px;font-family:var(--mono);margin-top:2px;' }, formatGoDateTime(s.lastFired)))
      }
      return h('div', {}, children)
    }
  },
  {
    title: t('rules.enabled'),
    key: 'enabled',
    width: 84,
    render: r => h('span', { class: `ops-state ${r.enabled ? 'live' : 'dead'}` }, t(r.enabled ? 'gw.enabled_yes' : 'state.disabled'))
  },
  ...(auth.isAdmin ? [{
    title: t('dash.col_actions'),
    key: 'action',
    width: 240,
    render: (r: EdgeRule) => h(NSpace, { size: 6, wrap: false }, () => [
      h(NButton, { class: 'ops-mini-button', size: 'small', type: 'info', onClick: () => openTestModal(r) }, () => t('rules.test')),
      h(NButton, { class: 'ops-mini-button', size: 'small', onClick: () => openEdit(r) }, () => t('devices.action_edit')),
      h(NButton, { class: 'ops-mini-button', size: 'small', type: 'error', onClick: () => onDeleteRule(r) }, () => t('gw.action_del'))
    ])
  }] : [])
])
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <h1 class="ops-title">{{ t('rules.title') }}</h1>
        <p class="ops-subtitle">{{ t('rules.subtitle') }}</p>
      </div>
      <div class="ops-actions">
        <button v-if="auth.isAdmin" class="ops-button primary" @click="openCreate">{{ t('rules.create') }}</button>
        <button class="ops-button" @click="refresh">{{ t('devices.refresh') }}</button>
      </div>
    </div>

    <div class="ops-table-card">
      <n-data-table :columns="columns" :data="rules" :loading="loading" :bordered="false" :pagination="rules.length > 20 ? { pageSize: 20 } : false" size="small" :scroll-x="1200">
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
      <div v-for="(c, idx) in form.conditions" :key="idx" class="ops-rule-row" style="grid-template-columns: 1.4fr 1.1fr 1fr auto;">
        <n-auto-complete v-model:value="c.tagName" size="small" :options="tagOptionsForGroup(form.groupId, c.tagName)" :placeholder="t('rules.placeholder_tag')" clearable />
        <n-select v-model:value="c.operator" size="small" :options="OPERATORS" />
        <n-input v-model:value="c.thresholdText" size="small" :disabled="isThresholdDisabled(c.operator)" :placeholder="thresholdPlaceholder(c.operator)" />
        <n-button size="small" type="error" @click="form.conditions.splice(idx, 1)">×</n-button>
      </div>

      <div style="display: flex; align-items: center; justify-content: space-between; margin: 12px 0 4px;">
        <strong>{{ t('rules.actions') }} ({{ form.actions.length }})</strong>
        <n-button size="small" @click="form.actions.push(newAction())">{{ t('rules.add_action') }}</n-button>
      </div>
      <p style="margin: 0 0 8px; font-size: 12px; color: var(--muted);">{{ t('rules.template_hint') }}</p>
      <div v-for="(a, idx) in form.actions" :key="idx" class="ops-rule-row" style="grid-template-columns: 1fr 2fr auto;">
        <n-select v-model:value="a.type" size="small" :options="ACTION_TYPES" />
        <div v-if="a.type === 'raise_alarm'" style="display: flex; gap: 6px;">
          <n-select v-model:value="a.severity" size="small" :options="SEVERITIES" style="width: 120px;" />
          <n-input v-model:value="a.message" size="small" :placeholder="t('rules.placeholder_alarm_msg')" />
        </div>
        <div v-else-if="a.type === 'write_tag'" style="display: flex; gap: 6px;">
          <n-select v-model:value="a.targetGroupId" size="small" :options="targetGroupOptions" style="width: 150px;" @update:value="ensureGroupTags" />
          <n-auto-complete v-model:value="a.targetTagName" size="small" :options="tagOptionsForGroup(a.targetGroupId, a.targetTagName)" :placeholder="t('rules.placeholder_target_tag')" clearable />
          <n-input v-model:value="a.valueText" size="small" :placeholder="t('rules.placeholder_value')" style="width: 90px;" />
        </div>
        <div v-else-if="a.type === 'emit_event'" style="display: flex; gap: 6px;">
          <n-input v-model:value="a.eventId" size="small" :placeholder="t('rules.placeholder_event_id')" style="width: 150px;" />
          <n-input v-model:value="a.message" size="small" :placeholder="t('rules.placeholder_event_msg')" />
        </div>
        <div v-else>
          <n-input v-model:value="a.message" size="small" :placeholder="t('rules.placeholder_log_msg')" />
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
          <n-input v-model:value="testValuesJson" type="textarea" :rows="3" placeholder='{"temperature": 92.5}' />
        </n-form-item>
        <n-form-item :label="t('rules.test_prev_values')">
          <n-input v-model:value="testPrevValuesJson" type="textarea" :rows="2" placeholder='{"temperature": 80.0}' />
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
              <th>{{ t('rules.col_tag') }}</th>
              <th>{{ t('rules.col_op') }}</th>
              <th>{{ t('rules.col_threshold') }}</th>
              <th>{{ t('rules.col_actual') }}</th>
              <th>{{ t('rules.col_quality') }}</th>
              <th>{{ t('rules.col_result') }}</th>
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
