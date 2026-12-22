<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { NButton, NSelect, NSpace, useMessage } from 'naive-ui'
import { useOperations } from '@/composables/useOperations'
import { useI18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import OpsTrendChart from '@/components/OpsTrendChart.vue'
import { formatGoDateTime } from '@/utils/time'
import { apiErrorMessage } from '@/utils/error'
import { listAlarms, ackAlarm, resolveAlarm, openValueStream, type AlarmRecord } from '@/api'

const { t } = useI18n()
const auth = useAuthStore()
const router = useRouter()
const message = useMessage()
const { data, error, recover, refresh, history } = useOperations()

const persistentAlarms = ref<AlarmRecord[]>([])
const persistentTotal = ref(0)
const statusFilter = ref<string>('all')
const severity = ref<string>('all')
const sourceFilter = ref<string>('')
const selectedId = ref('')
const recovering = ref(false)
const acting = ref(false)
let alarmStream: EventSource | null = null
let alarmRetry: number | null = null
let alarmStopped = false
let alarmGen = 0

function clearAlarmRetry() {
  if (alarmRetry != null) {
    window.clearTimeout(alarmRetry)
    alarmRetry = null
  }
}

function scheduleAlarmRetry() {
  if (alarmStopped) return
  clearAlarmRetry()
  alarmRetry = window.setTimeout(() => { void connectAlarmSSE() }, 2000)
}

function closeEventSource(es: EventSource | null) {
  if (!es) return
  es.onerror = null
  es.close()
}

const sourceOptions = computed(() => [
  { label: t('alarms.all'), value: '' },
  { label: 'tag', value: 'tag' },
  { label: 'rule', value: 'rule' },
  { label: 'group', value: 'group' },
  { label: 'connection', value: 'connection' },
  { label: 'north', value: 'north' }
])

async function loadPersistentAlarms() {
  try {
    const res = await listAlarms({
      status: statusFilter.value === 'all' ? undefined : statusFilter.value,
      severity: severity.value === 'all' ? undefined : severity.value,
      sourceType: sourceFilter.value || undefined,
      limit: 100
    })
    persistentAlarms.value = res.items || []
    persistentTotal.value = res.total || 0
  } catch (err: any) {
    message.error(apiErrorMessage(err, t('common.load_failed')))
  }
}

async function connectAlarmSSE() {
  if (alarmStopped) return
  const gen = ++alarmGen
  clearAlarmRetry()
  try {
    if (alarmStream) {
      const prev = alarmStream
      alarmStream = null
      closeEventSource(prev)
    }
    const es = await openValueStream()
    if (alarmStopped || gen !== alarmGen) {
      closeEventSource(es)
      return
    }
    es.addEventListener('alarm', () => {
      if (gen !== alarmGen) return
      void loadPersistentAlarms()
    })
    es.onerror = () => {
      if (gen !== alarmGen) return
      closeEventSource(es)
      if (alarmStream === es) alarmStream = null
      scheduleAlarmRetry()
    }
    alarmStream = es
  } catch {
    if (alarmStopped || gen !== alarmGen) return
    scheduleAlarmRetry()
  }
}

onMounted(() => {
  void loadPersistentAlarms()
  void connectAlarmSSE()
})

onUnmounted(() => {
  alarmStopped = true
  alarmGen++
  clearAlarmRetry()
  const prev = alarmStream
  alarmStream = null
  closeEventSource(prev)
})

watch([statusFilter, severity, sourceFilter], () => {
  void loadPersistentAlarms()
})

const alarms = computed(() => persistentAlarms.value)
const selected = computed(() => persistentAlarms.value.find(item => item.id === selectedId.value) || persistentAlarms.value[0])
const canRecover = computed(() => auth.isAdmin && !!selected.value && ['group', 'tag', 'north', 'connection'].includes(selected.value.sourceType))

function targetRoute(rec?: AlarmRecord) {
  if (!rec) return '/topology'
  if (rec.sourceType === 'tag') {
    const gid = rec.sourceId.split(':')[0]
    return gid ? `/groups/${gid}` : '/groups'
  }
  if (rec.sourceType === 'group') return `/groups/${rec.sourceId}`
  if (rec.sourceType === 'connection') return '/connections'
  if (rec.sourceType === 'north') return '/northbound'
  if (rec.sourceType === 'rule') return '/rules'
  return '/topology'
}

const relatedValues = computed(() => {
  if (!selected.value) return []
  const gid = selected.value.sourceType === 'tag' ? selected.value.sourceId.split(':')[0] : selected.value.sourceId
  return data.value.recentValues.filter(item => item.groupId === gid).slice(0, 8)
})

const suggestions = computed(() => selected.value?.sourceType === 'north'
  ? [t('alarms.suggest.north_net'), t('alarms.suggest.north_auth'), t('alarms.suggest.north_restart')]
  : [t('alarms.suggest.south_net'), t('alarms.suggest.south_port'), t('alarms.suggest.south_reload')])

watch(alarms, items => {
  if ((!selectedId.value || !items.some(i => i.id === selectedId.value)) && items.length) {
    selectedId.value = items[0].id
  }
}, { immediate: true })

const time = formatGoDateTime

async function refreshAll() {
  await Promise.all([refresh(), loadPersistentAlarms()])
}

async function onAck() {
  if (!selected.value) return
  acting.value = true
  try {
    await ackAlarm(selected.value.id)
    message.success(t('alarms.status_acked'))
    await loadPersistentAlarms()
  } catch (err: any) {
    message.error(apiErrorMessage(err, t('common.save_failed')))
  } finally {
    acting.value = false
  }
}

async function onResolve() {
  if (!selected.value) return
  acting.value = true
  try {
    await resolveAlarm(selected.value.id)
    message.success(t('alarms.status_resolved'))
    await loadPersistentAlarms()
  } catch (err: any) {
    message.error(apiErrorMessage(err, t('common.save_failed')))
  } finally {
    acting.value = false
  }
}

async function retry() {
  if (!selected.value || !canRecover.value) return
  recovering.value = true
  const srcId = selected.value.sourceType === 'tag' ? selected.value.sourceId.split(':')[0] : selected.value.sourceId
  try {
    const ok = await recover(selected.value.sourceType, srcId)
    if (ok) {
      message.success(t('alarms.recheck_success'))
    } else {
      message.warning(t('common.reload_failed'))
    }
    await loadPersistentAlarms()
  } catch (cause: any) {
    message.error(apiErrorMessage(cause, t('common.reload_failed')))
  } finally {
    recovering.value = false
  }
}

const diagnosisTab = ref<'timeline' | 'metrics' | 'device'>('timeline')
const NOTES_KEY = 'jetlinks_edge_alarm_notes'
interface LocalNote { time: string; text: string }
const noteText = ref('')
const alarmNotes = ref<Record<string, LocalNote[]>>(loadNotes())

function loadNotes(): Record<string, LocalNote[]> {
  try {
    const raw = localStorage.getItem(NOTES_KEY)
    return raw ? JSON.parse(raw) : {}
  } catch {
    return {}
  }
}

const currentNotes = computed(() => selected.value ? (alarmNotes.value[selected.value.id] || []) : [])

function saveNote() {
  if (!selected.value) return
  const text = noteText.value.trim()
  if (!text) {
    message.warning(t('alarms.record_empty'))
    return
  }
  const id = selected.value.id
  const list = [...(alarmNotes.value[id] || []), { time: new Date().toISOString(), text }]
  alarmNotes.value = { ...alarmNotes.value, [id]: list }
  try {
    localStorage.setItem(NOTES_KEY, JSON.stringify(alarmNotes.value))
  } catch {
    // ignore storage quota errors
  }
  noteText.value = ''
  message.success(t('alarms.record_saved'))
}

function statusLabel(st: string) {
  if (st === 'acknowledged') return t('alarms.status_acked')
  if (st === 'resolved') return t('alarms.status_resolved')
  return t('alarms.status_active')
}
</script>

<template>
  <div class="ops-page alarm-page">
    <div class="ops-heading" style="padding: 16px 20px 0 20px;">
      <div>
        <h1 class="ops-title">{{ t('nav.alarms') }}</h1>
        <p class="ops-subtitle">{{ t('alarms.history_total') }}: {{ persistentTotal }} · {{ t('alarms.details_diagnosis') }}</p>
      </div>
      <div class="ops-actions">
        <button class="ops-button" @click="refreshAll">{{ t('devices.refresh') }}</button>
      </div>
    </div>
    <div v-if="error" class="ops-error" style="margin: 10px 20px 0 20px;">{{ error }}</div>
    <div class="alarm-layout">
      <section class="queue-column">
        <header>
          <strong>{{ t('alarms.queue') }} <small>({{ persistentTotal }})</small></strong>
          <n-select v-model:value="sourceFilter" :options="sourceOptions" size="tiny" style="width: 110px;" />
        </header>
        <div class="severity-tabs" style="grid-template-columns: repeat(4, 1fr);">
          <button :class="{ active: statusFilter === 'all' }" @click="statusFilter = 'all'">{{ t('alarms.all') }}</button>
          <button :class="{ active: statusFilter === 'active' }" @click="statusFilter = 'active'">{{ t('alarms.status_active') }}</button>
          <button :class="{ active: statusFilter === 'acknowledged' }" @click="statusFilter = 'acknowledged'">{{ t('alarms.status_acked') }}</button>
          <button :class="{ active: statusFilter === 'resolved' }" @click="statusFilter = 'resolved'">{{ t('alarms.status_resolved') }}</button>
        </div>
        <div class="severity-tabs">
          <button :class="{ active: severity === 'all' }" @click="severity = 'all'">{{ t('common.all') }}</button>
          <button :class="{ active: severity === 'critical' }" @click="severity = 'critical'">{{ t('severity.critical') }}</button>
          <button :class="{ active: severity === 'warning' }" @click="severity = 'warning'">{{ t('severity.warning') }}</button>
        </div>
        <button v-for="alarm in alarms" :key="alarm.id" class="alarm-card" :class="{ selected: selected?.id === alarm.id, critical: alarm.severity === 'critical' }" @click="selectedId = alarm.id">
          <span><time>{{ time(alarm.lastSeenAt || alarm.firstSeenAt) }}</time><b>{{ t('severity.' + alarm.severity) }}</b></span>
          <strong>{{ alarm.sourceName }} · {{ alarm.message }}</strong>
          <small>{{ alarm.sourceType }} / {{ alarm.sourceId }} · x{{ alarm.count }}</small>
          <em>{{ statusLabel(alarm.status) }}</em>
        </button>
        <div v-if="!alarms.length" class="ops-empty">{{ t('dash.no_active_alarms') }}</div>
      </section>

      <main class="diagnosis-column">
        <h1>{{ t('alarms.details_diagnosis') }}</h1>
        <template v-if="selected">
          <section class="incident-summary">
            <div style="display: flex; align-items: flex-start; justify-content: space-between; gap: 12px;">
              <div>
                <b>{{ t('severity.' + selected.severity) }}</b>
                <h2>{{ selected.sourceName }} — {{ selected.message }}</h2>
                <p>{{ selected.sourceType }} / {{ selected.sourceId }}<span v-if="selected.ruleId"> · {{ t('alarms.col_rule_id') }}: {{ selected.ruleId }}</span></p>
              </div>
              <n-space v-if="auth.isAdmin" size="small">
                <n-button size="small" type="warning" :loading="acting" :disabled="selected.status !== 'active'" @click="onAck">{{ t('alarms.ack') }}</n-button>
                <n-button size="small" type="primary" :loading="acting" :disabled="selected.status === 'resolved'" @click="onResolve">{{ t('alarms.resolve') }}</n-button>
              </n-space>
            </div>
            <dl>
              <dt>{{ t('alarms.first_time') }}</dt><dd>{{ time(selected.firstSeenAt) }}</dd>
              <dt>{{ t('alarms.status') }}</dt><dd>{{ statusLabel(selected.status) }} ({{ t('alarms.count') }}: {{ selected.count }})</dd>
              <dt>{{ t('alarms.id') }}</dt><dd>{{ selected.id }}<span v-if="selected.ackedBy"> · {{ t('alarms.acked_by') }}: {{ selected.ackedBy }}</span></dd>
            </dl>
          </section>
          <div class="diagnosis-tabs" role="tablist">
            <button type="button" :class="{ active: diagnosisTab === 'timeline' }" @click="diagnosisTab = 'timeline'">{{ t('alarms.evidence_timeline') }}</button>
            <button type="button" :class="{ active: diagnosisTab === 'metrics' }" @click="diagnosisTab = 'metrics'">{{ t('alarms.metrics') }}</button>
            <button type="button" :class="{ active: diagnosisTab === 'device' }" @click="diagnosisTab = 'device'">{{ t('alarms.device_info') }}</button>
          </div>
          <div v-if="diagnosisTab === 'timeline'" class="diagnosis-grid">
            <section class="timeline ops-panel"><header class="ops-panel-header"><h2 class="ops-panel-title">{{ t('alarms.diagnosis_overview') }}</h2></header><div class="timeline-list"><div><b class="bad"></b><span>{{ time(selected.firstSeenAt) }}</span><strong>{{ t('alarms.detect_fault') }}</strong><small>{{ selected.message }}</small></div><div><b class="warn"></b><span>{{ time(selected.lastSeenAt) }}</span><strong>{{ statusLabel(selected.status) }}</strong><small>{{ t('alarms.count') }}: {{ selected.count }}</small></div><div><b class="good"></b><span>{{ selected.resolvedAt ? time(selected.resolvedAt) : t('alarms.after_ops') }}</span><strong>{{ t('alarms.auto_recheck') }}</strong><small>{{ t('alarms.clear_desc') }}</small></div></div></section>
            <section class="evidence ops-panel"><header class="ops-panel-header"><h2 class="ops-panel-title">{{ t('alarms.trend') }}</h2><span class="ops-panel-meta">{{ t('dash.realtime_snapshot') }}</span></header><div class="chart"><OpsTrendChart :healthy="history.healthy" :warning="history.warning" :critical="history.critical" :timestamps="history.timestamps" /></div><h3>{{ t('alarms.recent_tags') }}</h3><table class="ops-table"><thead><tr><th>{{ t('alarms.col_tag_name') }}</th><th>{{ t('alarms.col_live_val') }}</th><th>{{ t('alarms.col_quality') }}</th><th>{{ t('tags.col_update_time') }}</th></tr></thead><tbody><tr v-for="item in relatedValues" :key="item.tagId"><td>{{ item.name }}</td><td>{{ item.value }}</td><td :class="item.quality === 'good' ? 'good' : 'bad'">{{ t(item.quality === 'good' ? 'tags.quality_good' : 'tags.quality_bad') }}</td><td>{{ time(item.time) }}</td></tr></tbody></table><div v-if="!relatedValues.length" class="small-empty">{{ t('alarms.empty_recent') }}</div></section>
          </div>
          <div v-else-if="diagnosisTab === 'metrics'" class="diagnosis-single">
            <section class="evidence ops-panel"><header class="ops-panel-header"><h2 class="ops-panel-title">{{ t('alarms.trend') }}</h2><span class="ops-panel-meta">{{ t('dash.realtime_snapshot') }}</span></header><div class="chart chart-tall"><OpsTrendChart :healthy="history.healthy" :warning="history.warning" :critical="history.critical" :timestamps="history.timestamps" /></div><h3>{{ t('alarms.recent_tags') }}</h3><table class="ops-table"><thead><tr><th>{{ t('alarms.col_tag_name') }}</th><th>{{ t('alarms.col_live_val') }}</th><th>{{ t('alarms.col_quality') }}</th><th>{{ t('tags.col_update_time') }}</th></tr></thead><tbody><tr v-for="item in relatedValues" :key="item.tagId"><td>{{ item.name }}</td><td>{{ item.value }}</td><td :class="item.quality === 'good' ? 'good' : 'bad'">{{ t(item.quality === 'good' ? 'tags.quality_good' : 'tags.quality_bad') }}</td><td>{{ time(item.time) }}</td></tr></tbody></table><div v-if="!relatedValues.length" class="small-empty">{{ t('alarms.empty_recent') }}</div></section>
          </div>
          <div v-else class="diagnosis-single">
            <section class="ops-panel device-meta-panel">
              <header class="ops-panel-header">
                <h2 class="ops-panel-title">{{ t('alarms.device_section_title') }}</h2>
                <button class="ops-button" @click="router.push(targetRoute(selected))">{{ t('alarms.open_detail') }}</button>
              </header>
              <dl class="device-meta-grid">
                <div><dt>{{ t('alarms.col_source_type') }}</dt><dd class="ops-mono">{{ selected.sourceType }}</dd></div>
                <div><dt>{{ t('alarms.col_source_id') }}</dt><dd class="ops-mono">{{ selected.sourceId }}</dd></div>
                <div><dt>{{ t('alarms.col_dedupe') }}</dt><dd class="ops-mono">{{ selected.dedupeKey }}</dd></div>
                <div><dt>{{ t('alarms.col_rule_id') }}</dt><dd class="ops-mono">{{ selected.ruleId || '—' }}</dd></div>
                <div><dt>{{ t('alarms.col_acked_at') }}</dt><dd>{{ selected.ackedAt ? time(selected.ackedAt) : '—' }}</dd></div>
                <div><dt>{{ t('alarms.col_resolved_at') }}</dt><dd>{{ selected.resolvedAt ? time(selected.resolvedAt) : '—' }}</dd></div>
              </dl>
            </section>
          </div>
        </template>
        <div v-else class="ops-empty full-empty">{{ t('alarms.system_ok') }}</div>
      </main>

      <aside class="recovery-column">
        <h1>{{ t('alarms.details_diagnosis') }}</h1>
        <section><h2>{{ t('alarms.rca') }}</h2><p v-if="selected">{{ t('alarms.evidence_desc').replace('{msg}', selected.message) }}</p><ul><li v-for="item in suggestions" :key="item">{{ item }}</li></ul></section>
        <section><h2>{{ t('alarms.recommend') }}</h2><ol><li v-for="(item, index) in suggestions" :key="item"><b>{{ index + 1 }}</b>{{ item }}</li></ol></section>
        <section class="quick-actions"><h2>{{ t('alarms.quick_ops') }}</h2><button v-if="auth.isAdmin" :disabled="!canRecover || recovering" @click="retry">{{ recovering ? t('alarms.rechecking') : t('alarms.recheck') }}</button><button :disabled="!selected" @click="selected && router.push(targetRoute(selected))">{{ t('alarms.open_detail') }}</button><button @click="router.push('/topology')">{{ t('alarms.view_topo') }}</button></section>
        <section>
          <h2>{{ t('alarms.records') }}</h2>
          <textarea v-model="noteText" :disabled="!selected" :placeholder="t('alarms.record_placeholder')"></textarea>
          <button class="record" type="button" :disabled="!selected" @click="saveNote">{{ t('alarms.record') }}</button>
          <div v-if="currentNotes.length" class="note-list">
            <div v-for="(note, idx) in currentNotes" :key="idx" class="note-item">
              <small>{{ time(note.time) }}</small>
              <p>{{ note.text }}</p>
            </div>
          </div>
          <div v-else class="small-empty">{{ t('alarms.no_records') }}</div>
        </section>
      </aside>
    </div>
  </div>
</template>

<style scoped>
.alarm-page { margin: -18px -20px -28px; width: auto; display: flex; flex-direction: column; }
.alarm-layout { flex: 1; min-height: calc(100vh - 128px); display: grid; grid-template-columns: 360px minmax(560px, 1fr) 320px; }
.queue-column, .diagnosis-column, .recovery-column { min-width: 0; border-right: 1px solid var(--line); background: var(--surface); }
.recovery-column { border: 0; }
.queue-column > header, .diagnosis-column > h1, .recovery-column > h1 { height: 56px; display: flex; align-items: center; justify-content: space-between; margin: 0; padding: 0 16px; border-bottom: 1px solid var(--line); color: var(--text); font-size: 16px; }
.queue-column header small { color: var(--muted); }
.queue-column header button { min-height: 30px; border: 1px solid var(--line); background: var(--surface-2); color: var(--muted); font-size: 12px; }
.severity-tabs { height: 46px; display: grid; grid-template-columns: repeat(3, 1fr); gap: 4px; padding: 6px 10px; border-bottom: 1px solid var(--line); }
.severity-tabs button { border: 0; background: transparent; color: var(--muted); font-size: 12px; cursor: pointer; }
.severity-tabs button.active { color: var(--cyan); background: var(--surface-3); }
.alarm-card { width: 100%; min-height: 126px; display: flex; flex-direction: column; gap: 8px; padding: 14px 16px; border: 0; border-bottom: 1px solid var(--line); background: transparent; color: inherit; text-align: left; cursor: pointer; }
.alarm-card:hover, .alarm-card.selected { background: var(--surface-3); box-shadow: inset 2px 0 var(--amber); }
.alarm-card.selected.critical { box-shadow: inset 2px 0 var(--red); }
.alarm-card span { display: flex; gap: 10px; }
.alarm-card time, .alarm-card small { color: var(--muted); font-size: 12px; }
.alarm-card b { color: var(--amber); font-size: 12px; }
.alarm-card.critical b { color: var(--red); }
.alarm-card strong { color: var(--text); font-size: 14px; }
.alarm-card em { align-self: flex-start; padding: 3px 8px; background: var(--surface-2); color: var(--muted); font-size: 12px; font-style: normal; }
.incident-summary { margin: 16px; padding: 18px; border: 1px solid var(--line); }
.incident-summary > div { border-bottom: 1px solid var(--line); padding-bottom: 14px; }
.incident-summary b { color: var(--red); font-size: 13px; }
.incident-summary h2 { display: inline; margin-left: 10px; color: var(--text); font-size: 18px; }
.incident-summary p { margin: 8px 0 0; color: var(--muted); font-size: 13px; }
.incident-summary dl { display: grid; grid-template-columns: repeat(3, 1fr); margin: 14px 0 0; }
.incident-summary dt { color: var(--dim); font-size: 12px; }
.incident-summary dd { margin: 6px 0 0; color: var(--muted); font-size: 13px; word-break: break-all; }
.diagnosis-tabs { height: 42px; display: flex; gap: 22px; align-items: center; padding: 0 16px; border-bottom: 1px solid var(--line); }
.diagnosis-tabs button { height: 42px; padding: 0; border: 0; border-bottom: 2px solid transparent; background: transparent; color: var(--muted); font-size: 13px; cursor: pointer; }
.diagnosis-tabs button:hover { color: var(--text); }
.diagnosis-tabs button.active { border-bottom-color: var(--cyan); color: var(--cyan); font-weight: 600; }
.diagnosis-grid { display: grid; grid-template-columns: 270px minmax(0, 1fr); gap: 12px; padding: 12px 16px; }
.diagnosis-single { padding: 12px 16px; }
.device-meta-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; margin: 0; padding: 16px; }
.device-meta-grid dt { color: var(--dim); font-size: 12px; }
.device-meta-grid dd { margin: 4px 0 0; color: var(--text); font-size: 13px; word-break: break-all; }
.timeline-list { padding: 14px; }
.timeline-list div { min-height: 96px; position: relative; padding-left: 20px; border-left: 1px solid var(--line-strong); }
.timeline-list b { position: absolute; left: -4px; top: 1px; width: 8px; height: 8px; border-radius: 50%; background: currentColor; }
.timeline-list span, .timeline-list strong, .timeline-list small { display: block; }
.timeline-list span { color: var(--muted); font-size: 12px; }
.timeline-list strong { margin: 7px 0 5px; color: var(--text); font-size: 13px; }
.timeline-list small { color: var(--dim); font-size: 12px; }
.chart { height: 220px; padding: 12px; }
.chart-tall { height: 280px; }
.evidence h3 { margin: 0; padding: 12px; border-top: 1px solid var(--line); color: var(--muted); font-size: 13px; }
.small-empty { padding: 14px; color: var(--dim); font-size: 12px; text-align: center; }
.full-empty { min-height: 500px; }
.recovery-column section { margin: 12px; padding: 14px; border: 1px solid var(--line); }
.recovery-column h2 { margin: 0 0 12px; color: var(--text); font-size: 14px; }
.recovery-column p, .recovery-column li { color: var(--muted); font-size: 12px; line-height: 1.7; }
.recovery-column ul, .recovery-column ol { padding-left: 16px; }
.recovery-column ol { list-style: none; padding: 0; }
.recovery-column ol li { display: flex; align-items: center; gap: 8px; margin-bottom: 8px; }
.recovery-column ol b { width: 20px; height: 20px; display: grid; place-items: center; border-radius: 50%; background: var(--surface-3); color: var(--muted); }
.quick-actions button, .record { width: 100%; min-height: 40px; margin-bottom: 8px; border: 1px solid var(--line); background: var(--surface-2); color: var(--text); font-size: 13px; cursor: pointer; }
.quick-actions button:first-of-type, .record { border-color: #1f6575; color: var(--cyan); }
.quick-actions button:disabled, .record:disabled { opacity: 0.5; cursor: not-allowed; }
.recovery-column textarea { width: 100%; min-height: 80px; padding: 8px; border: 1px solid var(--line); background: var(--surface-2); color: var(--text); font-size: 13px; resize: vertical; }
.note-list { margin-top: 8px; display: grid; gap: 8px; max-height: 220px; overflow-y: auto; }
.note-item { padding: 8px 10px; border: 1px solid var(--line); background: var(--surface-2); }
.note-item small { color: var(--dim); font-size: 11px; }
.note-item p { margin: 4px 0 0; color: var(--text); font-size: 12px; white-space: pre-wrap; }

@media (max-width: 1200px) {
  .alarm-layout { grid-template-columns: 280px 1fr; }
  .recovery-column {
    grid-column: 1 / -1;
    border-top: 1px solid var(--line);
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .recovery-column > h1 { grid-column: 1 / -1; }
}
@media (max-width: 800px) {
  .alarm-page { margin: 0; }
  .alarm-layout { grid-template-columns: 1fr; }
  .recovery-column { grid-template-columns: 1fr; }
  .queue-column { max-height: 380px; overflow-y: auto; }
  .diagnosis-grid, .device-meta-grid { grid-template-columns: 1fr; }
}
</style>
