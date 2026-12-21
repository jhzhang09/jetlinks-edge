<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { NButton, NFormItem, NInput, NInputNumber, NSelect, NSwitch, NText } from 'naive-ui'
import type { ConfigField } from '@/api'
import { useI18n } from '@/i18n'

const props = defineProps<{
  modelValue: Record<string, any>
  schema: ConfigField[]
}>()

const emit = defineEmits<{
  'update:modelValue': [value: Record<string, any>]
}>()

const { t } = useI18n()

function update(key: string, value: any) {
  emit('update:modelValue', { ...(props.modelValue || {}), [key]: value })
}

const areaOptions = computed(() => [
  { label: t('addr.coil'), value: 0 },
  { label: t('addr.discrete'), value: 1 },
  { label: t('addr.input'), value: 3 },
  { label: t('addr.holding'), value: 4 }
])

function isPlainPLCAddress(raw: unknown) {
  if (raw === undefined || raw === null || String(raw).trim() === '') return true
  return /^[0134]\d{4,5}$/.test(String(raw).trim())
}

const manualAddress = ref(!isPlainPLCAddress(props.modelValue?.address))

watch(() => props.modelValue?.address, (val) => {
  if (!isPlainPLCAddress(val)) {
    manualAddress.value = true
  }
})

function toggleAddressMode() {
  if (manualAddress.value && !isPlainPLCAddress(props.modelValue?.address)) {
    writeAddress(4, 0)
  }
  manualAddress.value = !manualAddress.value
}

function parsePLC(raw: unknown) {
  const text = String(raw ?? '').trim()
  if (!/^[0134]\d{4,5}$/.test(text)) return { area: 4, offset: 0 }
  const area = Number(text[0])
  const number = Number(text.slice(1))
  if (!Number.isFinite(number) || number < 1) return { area: 4, offset: 0 }
  return { area, offset: number - 1 }
}

function formatPLC(area: number, offset: number) {
  const number = Math.max(0, offset) + 1
  if (number >= 10000) return `${area}${String(number).padStart(5, '0')}`
  return `${area}${String(number).padStart(4, '0')}`
}

function functionCode(area: number) {
  if (area === 0) return '01'
  if (area === 1) return '02'
  if (area === 3) return '04'
  return '03'
}

function writeAddress(area: number, offset: number) {
  update('address', formatPLC(area, offset))
}

function addressHint(raw: unknown) {
  const parsed = parsePLC(raw)
  return `${t('addr.plc')} ${formatPLC(parsed.area, parsed.offset)} · ${t('addr.fc')} ${functionCode(parsed.area)}`
}

watch(() => props.schema, () => {
  const current = props.modelValue?.address
  if (props.schema?.some(field => field.key === 'address') && isPlainPLCAddress(current) && String(current ?? '').trim() === '') {
    writeAddress(4, 0)
  }
}, { immediate: true })

function selectOptions(field: ConfigField): any[] {
  return field.options || []
}
</script>

<template>
  <template v-for="field in schema" :key="field.key">
    <n-form-item :label="field.key === 'address' ? t('tags.address') : field.label" :required="field.required">
      <div class="field-stack">
        <div v-if="field.key === 'address'" class="address-editor">
          <div class="address-row">
            <template v-if="!manualAddress && isPlainPLCAddress(modelValue?.[field.key])">
              <n-select
                :value="parsePLC(modelValue?.[field.key]).area"
                :options="areaOptions"
                @update:value="(area: number) => writeAddress(area, parsePLC(modelValue?.[field.key]).offset)"
              />
              <n-input-number
                :value="parsePLC(modelValue?.[field.key]).offset"
                :min="0"
                :max="65535"
                :placeholder="t('addr.offset_hint')"
                @update:value="(offset: number | null) => writeAddress(parsePLC(modelValue?.[field.key]).area, offset ?? 0)"
              />
            </template>
            <n-input
              v-else
              :value="modelValue?.[field.key]"
              :placeholder="field.placeholder || '40001 / 40001.3'"
              @update:value="update(field.key, $event)"
            />
            <n-button size="small" tertiary @click="toggleAddressMode">
              {{ t(manualAddress ? 'addr.mode_wizard' : 'addr.mode_manual') }}
            </n-button>
          </div>
          <n-text v-if="!manualAddress && isPlainPLCAddress(modelValue?.[field.key])" depth="3" class="description">
            {{ t('addr.offset_hint') }} · {{ addressHint(modelValue?.[field.key]) }}
          </n-text>
        </div>
        <n-input-number
          v-else-if="field.type === 'number'"
          :value="modelValue?.[field.key]"
          :min="field.min"
          :max="field.max"
          :step="field.step"
          :placeholder="field.placeholder"
          style="width: 100%"
          @update:value="update(field.key, $event)"
        />
        <n-switch
          v-else-if="field.type === 'boolean'"
          :value="modelValue?.[field.key]"
          @update:value="update(field.key, $event)"
        />
        <n-select
          v-else-if="field.type === 'select'"
          :value="modelValue?.[field.key]"
          :options="selectOptions(field)"
          :placeholder="field.placeholder"
          @update:value="update(field.key, $event)"
        />
        <n-input
          v-else
          :value="modelValue?.[field.key]"
          :type="field.type === 'password' ? 'password' : field.type === 'textarea' ? 'textarea' : 'text'"
          :placeholder="field.placeholder"
          :show-password-on="field.type === 'password' ? 'click' : undefined"
          @update:value="update(field.key, $event)"
        />
        <n-text v-if="field.description" depth="3" class="description">{{ field.description }}</n-text>
      </div>
    </n-form-item>
  </template>
</template>

<style scoped>
.field-stack {
  width: 100%;
  display: flex;
  flex-direction: column;
  align-items: stretch;
}
.description {
  display: block;
  margin-top: 4px;
  font-size: 12px;
  line-height: 1.4;
}
.address-editor { width: 100%; }
.address-row { display: flex; gap: 8px; align-items: center; }
.address-row > :first-child { flex: 1.4; }
.address-row > :nth-child(2) { flex: 1; }
</style>
