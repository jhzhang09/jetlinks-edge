<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NForm,
  NFormItem,
  NInput,
  NInputNumber,
  NModal,
  NSelect,
  NSlider,
  NSpace,
  NSwitch,
  useMessage
} from 'naive-ui'
import { writeTag, type TagWriteOptions, type TagWriteResponse } from '@/api'
import { useI18n } from '@/i18n'
import { apiErrorMessage } from '@/utils/error'

export interface WritableTagTarget {
  id: string
  name: string
  address?: string
  type: string
  access: string
  valueMap?: Record<string, string>
  writeMin?: number | null
  writeMax?: number | null
  description?: string
}

const props = defineProps<{
  show: boolean
  tag: WritableTagTarget | null
  currentValue?: any
  currentQuality?: string
}>()

const emit = defineEmits<{
  (e: 'update:show', value: boolean): void
  (e: 'written', payload: TagWriteResponse): void
}>()

const { t } = useI18n()
const msg = useMessage()

const PULSE_PRESETS = [200, 500, 1000, 2000]

const boolVal = ref(true)
const numVal = ref<number | null>(0)
const textVal = ref('')
const useRawInput = ref(false)
const pulseEnabled = ref(false)
const pulseMs = ref<number | null>(500)
const pulseResetNum = ref<number | null>(0)
const readBack = ref(true)
const confirming = ref(false)
const submitting = ref(false)

const isBool = computed(() => (props.tag?.type || '').toLowerCase() === 'bool')
const isNumeric = computed(() => {
  const tp = (props.tag?.type || '').toLowerCase()
  return ['int16', 'uint16', 'int32', 'uint32', 'int64', 'uint64', 'float32', 'float64'].includes(tp)
})
const isInteger = computed(() => {
  const tp = (props.tag?.type || '').toLowerCase()
  return ['int16', 'uint16', 'int32', 'uint32', 'int64', 'uint64'].includes(tp)
})
const isWriteOnly = computed(() => props.tag?.access === 'wo')
const supportsPulse = computed(() => isBool.value || isNumeric.value)

const hasBounds = computed(() => {
  const min = props.tag?.writeMin
  const max = props.tag?.writeMax
  return min !== undefined && min !== null && max !== undefined && max !== null && max > min
})

const mapEntries = computed(() => {
  const vm = props.tag?.valueMap
  if (!vm) return []
  return Object.entries(vm).map(([raw, label]) => ({ raw, label }))
})

const boolLabels = computed(() => {
  const vm = props.tag?.valueMap || {}
  const onLabel = vm['true'] || vm['1'] || t('write.bool_on')
  const offLabel = vm['false'] || vm['0'] || t('write.bool_off')
  return { on: onLabel, off: offLabel }
})

const selectOptions = computed(() =>
  mapEntries.value.map(item => ({
    label: `${item.label} (${item.raw})`,
    value: item.raw
  }))
)

const rangeHintText = computed(() => {
  const min = props.tag?.writeMin
  const max = props.tag?.writeMax
  if (min != null && max != null) {
    return t('write.range_hint').replace('{min}', String(min)).replace('{max}', String(max))
  }
  if (min != null) return t('write.min_hint').replace('{min}', String(min))
  if (max != null) return t('write.max_hint').replace('{max}', String(max))
  return ''
})

const sliderStep = computed(() => {
  if (!hasBounds.value) return 1
  if (isInteger.value) return 1
  const span = (props.tag!.writeMax as number) - (props.tag!.writeMin as number)
  if (span <= 1) return 0.01
  if (span <= 20) return 0.1
  return 1
})

function parseRawMappedValue(raw: string): any {
  if (isBool.value) {
    return raw === 'true' || raw === '1'
  }
  if (isNumeric.value && raw !== '' && !isNaN(Number(raw))) {
    return Number(raw)
  }
  return raw
}

function effectiveValue(): { ok: true; value: any } | { ok: false; error: string } {
  if (!props.tag) return { ok: false, error: t('write.invalid_value') }
  if (isBool.value) {
    return { ok: true, value: boolVal.value }
  }
  if (mapEntries.value.length > 0 && !useRawInput.value) {
    if (textVal.value === '') return { ok: false, error: t('write.invalid_value') }
    const val = parseRawMappedValue(textVal.value)
    if (isNumeric.value && typeof val === 'number' && !checkNumericBounds(val)) {
      return { ok: false, error: t('write.out_of_range') }
    }
    return { ok: true, value: val }
  }
  if (isNumeric.value) {
    if (numVal.value === null || numVal.value === undefined || Number.isNaN(numVal.value)) {
      return { ok: false, error: t('write.invalid_value') }
    }
    if (!checkNumericBounds(numVal.value)) {
      return { ok: false, error: t('write.out_of_range') }
    }
    return { ok: true, value: numVal.value }
  }
  return { ok: true, value: textVal.value }
}

function checkNumericBounds(v: number): boolean {
  const min = props.tag?.writeMin
  const max = props.tag?.writeMax
  if (min != null && v < min) return false
  if (max != null && v > max) return false
  return true
}

const previewValueText = computed(() => {
  const eff = effectiveValue()
  if (!eff.ok) return '—'
  if (typeof eff.value === 'boolean') return eff.value ? `${boolLabels.value.on}` : `${boolLabels.value.off}`
  return String(eff.value)
})

const resetPreviewValue = computed(() => {
  if (isBool.value) return !boolVal.value
  return pulseResetNum.value ?? 0
})

const resetPreviewText = computed(() => {
  if (isBool.value) {
    return resetPreviewValue.value ? boolLabels.value.on : boolLabels.value.off
  }
  return String(resetPreviewValue.value)
})

const confirmText = computed(() => {
  const name = props.tag?.name || ''
  if (pulseEnabled.value && supportsPulse.value && pulseMs.value) {
    return t('write.confirm_pulse_prompt')
      .replace('{name}', name)
      .replace('{value}', previewValueText.value)
      .replace('{ms}', String(pulseMs.value))
      .replace('{reset}', resetPreviewText.value)
  }
  return t('write.confirm_prompt')
    .replace('{name}', name)
    .replace('{value}', previewValueText.value)
})

function initForm() {
  confirming.value = false
  pulseEnabled.value = false
  pulseMs.value = 500
  useRawInput.value = false
  readBack.value = !isWriteOnly.value

  const cur = props.currentValue
  if (isBool.value) {
    boolVal.value = typeof cur === 'boolean' ? !cur : true
  } else if (isNumeric.value) {
    const parsed = typeof cur === 'number' ? cur : (cur !== undefined && cur !== null && cur !== '' && !isNaN(Number(cur)) ? Number(cur) : null)
    const min = props.tag?.writeMin
    const max = props.tag?.writeMax
    if (parsed !== null) {
      let clamped = parsed
      if (min != null && clamped < min) clamped = min
      if (max != null && clamped > max) clamped = max
      numVal.value = clamped
    } else if (min != null) {
      numVal.value = min
    } else {
      numVal.value = 0
    }
    if (min != null && (0 < min)) pulseResetNum.value = min
    else if (max != null && (0 > max)) pulseResetNum.value = max
    else pulseResetNum.value = 0
    textVal.value = mapEntries.value.length > 0 ? mapEntries.value[0].raw : ''
  } else {
    textVal.value = mapEntries.value.length > 0
      ? mapEntries.value[0].raw
      : (cur !== undefined && cur !== null ? String(cur) : '')
  }
}

watch(() => [props.show, props.tag?.id], ([show]) => {
  if (show && props.tag) {
    initForm()
  }
})

watch([boolVal, numVal, textVal, useRawInput, pulseEnabled, pulseMs, pulseResetNum, readBack], () => {
  confirming.value = false
})

function closeModal() {
  if (submitting.value) return
  confirming.value = false
  emit('update:show', false)
}

function onPrimaryClick() {
  const eff = effectiveValue()
  if (eff.ok === false) {
    msg.error(eff.error)
    return
  }
  if (pulseEnabled.value && supportsPulse.value) {
    const ms = pulseMs.value ?? 0
    if (ms < 10 || ms > 60000) {
      msg.error(t('write.invalid_value'))
      return
    }
    if (isNumeric.value && (pulseResetNum.value === null || !checkNumericBounds(pulseResetNum.value))) {
      msg.error(t('write.out_of_range'))
      return
    }
  }
  confirming.value = true
}

async function executeWrite() {
  if (!props.tag) return
  const eff = effectiveValue()
  if (eff.ok === false) {
    msg.error(eff.error)
    confirming.value = false
    return
  }
  const options: TagWriteOptions = {
    readBack: isWriteOnly.value ? false : readBack.value
  }
  if (pulseEnabled.value && supportsPulse.value && pulseMs.value) {
    options.pulseMs = Math.round(pulseMs.value)
    options.pulseReset = resetPreviewValue.value
  }
  submitting.value = true
  try {
    const res = await writeTag(props.tag.id, eff.value, options)
    if (res.readBackError) {
      msg.warning(t('write.readback_warn').replace('{error}', res.readBackError))
    } else if (res.pulseMs && res.readBack) {
      msg.success(
        t('write.ok_pulse_readback')
          .replace('{reset}', String(res.resetValue))
          .replace('{value}', JSON.stringify(res.readBack.value))
      )
    } else if (res.pulseMs) {
      msg.success(
        t('write.ok_pulse')
          .replace('{ms}', String(res.pulseMs))
          .replace('{reset}', String(res.resetValue))
      )
    } else if (res.readBack) {
      msg.success(t('write.ok_readback').replace('{value}', JSON.stringify(res.readBack.value)))
    } else {
      msg.success(t('tags.write_ok'))
    }
    emit('written', res)
    confirming.value = false
    emit('update:show', false)
  } catch (err: any) {
    msg.error(apiErrorMessage(err, t('common.save_failed')))
    confirming.value = false
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <n-modal
    :show="show"
    class="ops-dialog"
    preset="card"
    :title="t('write.title')"
    :mask-closable="!submitting"
    :closable="!submitting"
    style="width: 520px; max-width: calc(100vw - 32px);"
    @update:show="(v: boolean) => { if (!v) closeModal() }"
  >
    <div v-if="tag" class="twm-meta">
      <div class="twm-meta-row">
        <span class="twm-meta-label">{{ t('write.target') }}</span>
        <strong class="twm-meta-name">{{ tag.name }}</strong>
        <code class="ops-mono twm-meta-chip">{{ tag.address || '—' }}</code>
        <code class="ops-mono twm-meta-chip">{{ tag.type }}</code>
        <code class="ops-mono twm-meta-chip">{{ tag.access }}</code>
      </div>
      <div class="twm-meta-row">
        <span class="twm-meta-label">{{ t('write.current') }}</span>
        <span class="ops-mono">{{ currentValue !== undefined && currentValue !== null ? JSON.stringify(currentValue) : '—' }}</span>
        <span v-if="currentQuality" class="ops-state" :class="currentQuality === 'good' ? 'live' : 'err'">{{ currentQuality }}</span>
      </div>
      <div v-if="tag.description" class="twm-desc">{{ tag.description }}</div>
    </div>

    <n-form label-placement="top" size="small">
      <!-- Bool 开关控制 -->
      <n-form-item v-if="isBool" :label="t('write.value')">
        <div class="twm-bool-grid">
          <n-button
            :type="boolVal === true ? 'primary' : 'default'"
            :secondary="boolVal !== true"
            size="medium"
            @click="boolVal = true"
          >
            {{ boolLabels.on }}
          </n-button>
          <n-button
            :type="boolVal === false ? 'warning' : 'default'"
            :secondary="boolVal !== false"
            size="medium"
            @click="boolVal = false"
          >
            {{ boolLabels.off }}
          </n-button>
        </div>
      </n-form-item>

      <!-- 非 Bool 的 ValueMap 离散选择 -->
      <n-form-item v-else-if="mapEntries.length > 0 && !useRawInput" :label="t('write.value')">
        <div style="width: 100%; display: flex; flex-direction: column; gap: 8px;">
          <n-select v-model:value="textVal" :options="selectOptions" />
          <div style="display: flex; justify-content: space-between; align-items: center;">
            <span v-if="rangeHintText" class="twm-hint">{{ rangeHintText }}</span>
            <n-button text size="tiny" @click="useRawInput = true">{{ t('write.raw_input') }}</n-button>
          </div>
        </div>
      </n-form-item>

      <!-- 数值输入 + 可选范围滑块 -->
      <n-form-item v-else-if="isNumeric" :label="t('write.value')">
        <div style="width: 100%; display: flex; flex-direction: column; gap: 10px;">
          <n-input-number
            v-model:value="numVal"
            :min="tag?.writeMin ?? undefined"
            :max="tag?.writeMax ?? undefined"
            :step="sliderStep"
            style="width: 100%;"
          />
          <n-slider
            v-if="hasBounds && numVal !== null"
            v-model:value="numVal"
            :min="tag!.writeMin as number"
            :max="tag!.writeMax as number"
            :step="sliderStep"
          />
          <div v-if="rangeHintText || mapEntries.length > 0" style="display: flex; justify-content: space-between; align-items: center;">
            <span v-if="rangeHintText" class="twm-hint">{{ rangeHintText }}</span>
            <n-button v-if="mapEntries.length > 0" text size="tiny" @click="useRawInput = false">{{ t('write.mapped_select') }}</n-button>
          </div>
        </div>
      </n-form-item>

      <!-- 字符串 / 字节输入 -->
      <n-form-item v-else :label="t('write.value')">
        <div style="width: 100%; display: flex; flex-direction: column; gap: 8px;">
          <n-input v-model:value="textVal" />
          <n-button v-if="mapEntries.length > 0" text size="tiny" style="align-self: flex-end;" @click="useRawInput = false">{{ t('write.mapped_select') }}</n-button>
        </div>
      </n-form-item>

      <!-- 脉冲模式 -->
      <template v-if="supportsPulse">
        <n-form-item :label="t('write.pulse_enable')">
          <n-switch v-model:value="pulseEnabled" />
        </n-form-item>
        <div v-if="pulseEnabled" class="twm-pulse-box">
          <n-form-item :label="t('write.pulse_ms')">
            <div style="width: 100%; display: flex; flex-direction: column; gap: 8px;">
              <n-input-number v-model:value="pulseMs" :min="10" :max="60000" :step="100" style="width: 100%;" />
              <n-space size="small">
                <n-button
                  v-for="preset in PULSE_PRESETS"
                  :key="preset"
                  size="tiny"
                  :type="pulseMs === preset ? 'primary' : 'default'"
                  :secondary="pulseMs !== preset"
                  @click="pulseMs = preset"
                >
                  {{ preset }}ms
                </n-button>
              </n-space>
            </div>
          </n-form-item>
          <n-form-item v-if="isNumeric" :label="t('write.pulse_reset')">
            <n-input-number
              v-model:value="pulseResetNum"
              :min="tag?.writeMin ?? undefined"
              :max="tag?.writeMax ?? undefined"
              :step="sliderStep"
              style="width: 100%;"
            />
          </n-form-item>
          <div class="twm-hint">
            {{ t('write.pulse_auto_reset').replace('{ms}', String(pulseMs ?? 0)).replace('{reset}', resetPreviewText) }}
          </div>
        </div>
      </template>

      <!-- 写后立即回读 -->
      <n-form-item :label="t('write.readback_enable')">
        <div style="display: flex; align-items: center; gap: 10px;">
          <n-switch v-model:value="readBack" :disabled="isWriteOnly" />
          <span v-if="isWriteOnly" class="twm-hint">{{ t('write.readback_wo_hint') }}</span>
        </div>
      </n-form-item>
    </n-form>

    <!-- 二次确认条 -->
    <n-alert v-if="confirming" type="warning" show-icon style="margin-top: 8px;">
      {{ confirmText }}
    </n-alert>

    <template #footer>
      <div style="display: flex; justify-content: flex-end; gap: 8px;">
        <n-button size="small" :disabled="submitting" @click="confirming ? (confirming = false) : closeModal()">
          {{ t('tags.cancel') }}
        </n-button>
        <n-button v-if="!confirming" size="small" type="warning" @click="onPrimaryClick">
          {{ t('write.submit') }}
        </n-button>
        <n-button v-else size="small" type="error" :loading="submitting" @click="executeWrite">
          {{ t('write.confirm_btn') }}
        </n-button>
      </div>
    </template>
  </n-modal>
</template>

<style scoped>
.twm-meta {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px 12px;
  margin-bottom: 14px;
  border: 1px solid var(--line);
  border-radius: 6px;
  background: var(--panel-muted, rgba(255, 255, 255, 0.02));
}
.twm-meta-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 12px;
}
.twm-meta-label {
  color: var(--muted);
  min-width: 56px;
}
.twm-meta-name {
  color: var(--cyan);
}
.twm-meta-chip {
  padding: 1px 6px;
  border-radius: 4px;
  border: 1px solid var(--line);
  color: var(--amber);
  font-size: 11px;
}
.twm-desc {
  font-size: 12px;
  color: var(--dim);
}
.twm-bool-grid {
  width: 100%;
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}
.twm-pulse-box {
  padding: 10px 12px;
  margin-bottom: 12px;
  border: 1px dashed var(--line);
  border-radius: 6px;
}
.twm-hint {
  font-size: 12px;
  color: var(--dim);
}
</style>
