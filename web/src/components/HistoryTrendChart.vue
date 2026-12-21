<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import type { HistorySample } from '@/api'
import { useI18n } from '@/i18n'
import { useThemeStore } from '@/stores/theme'
import { formatGoDateTime, formatGoTime } from '@/utils/time'

interface ChartPoint {
  sample: HistorySample
  value: number
  timeMs: number
  label: string
}

const props = defineProps<{
  samples: HistorySample[]
}>()

const { t } = useI18n()
const themeStore = useThemeStore()
const isLight = computed(() => themeStore.theme === 'light')
const canvas = ref<HTMLCanvasElement>()
const hoverIndex = ref<number | null>(null)
const mousePos = ref({ x: 0, y: 0 })
let observer: ResizeObserver | undefined

function toNumeric(raw: any): number | null {
  if (typeof raw === 'number' && Number.isFinite(raw)) return raw
  if (typeof raw === 'string') {
    const trimmed = raw.trim()
    if (!trimmed) return null
    const parsed = Number(trimmed)
    if (Number.isFinite(parsed)) return parsed
  }
  return null
}

const points = computed<ChartPoint[]>(() => {
  const list: ChartPoint[] = []
  for (const sample of props.samples || []) {
    const num = toNumeric(sample.value)
    if (num === null) continue
    const ms = Date.parse(sample.sampledAt)
    list.push({
      sample,
      value: num,
      timeMs: Number.isFinite(ms) ? ms : 0,
      label: formatGoTime(sample.sampledAt)
    })
  }
  list.sort((a, b) => {
    if (a.timeMs !== b.timeMs) return a.timeMs - b.timeMs
    return (a.sample.id || 0) - (b.sample.id || 0)
  })
  return list
})

const stats = computed(() => {
  const pts = points.value
  if (!pts.length) return null
  let min = pts[0].value
  let max = pts[0].value
  let sum = 0
  for (const p of pts) {
    if (p.value < min) min = p.value
    if (p.value > max) max = p.value
    sum += p.value
  }
  return {
    min,
    max,
    avg: sum / pts.length,
    count: pts.length
  }
})

function formatValue(val: number): string {
  const abs = Math.abs(val)
  if (abs === 0) return '0'
  if (abs >= 1000) return val.toFixed(1)
  if (abs >= 10) return Number(val.toFixed(2)).toString()
  return Number(val.toFixed(4)).toString()
}

const hoverInfo = computed(() => {
  if (hoverIndex.value === null) return null
  const pt = points.value[hoverIndex.value]
  if (!pt) return null
  return {
    name: pt.sample.name,
    value: formatValue(pt.value),
    quality: pt.sample.quality,
    error: pt.sample.error,
    time: formatGoDateTime(pt.sample.sampledAt),
    x: mousePos.value.x,
    y: mousePos.value.y
  }
})

const tooltipStyle = computed(() => {
  if (!hoverInfo.value) return {}
  const chartWidth = canvas.value?.clientWidth || 300
  const isRightHalf = hoverInfo.value.x > chartWidth - 190
  return {
    left: isRightHalf ? `${Math.max(6, hoverInfo.value.x - 186)}px` : `${hoverInfo.value.x + 14}px`,
    top: `${Math.max(8, Math.min(hoverInfo.value.y - 44, (canvas.value?.clientHeight || 200) - 96))}px`
  }
})

function getBounds(width: number, height: number) {
  return {
    left: 56,
    top: 16,
    bottom: height - 26,
    right: width - 16
  }
}

function getYRange() {
  const s = stats.value
  if (!s) return { min: 0, max: 1 }
  if (s.min === s.max) {
    const pad = s.min === 0 ? 1 : Math.abs(s.min) * 0.1
    return { min: s.min - pad, max: s.max + pad }
  }
  const pad = (s.max - s.min) * 0.12
  return { min: s.min - pad, max: s.max + pad }
}

function pointX(index: number, len: number, left: number, right: number): number {
  if (len <= 1) return (left + right) / 2
  return left + ((right - left) * index) / (len - 1)
}

function pointY(value: number, yMin: number, yMax: number, top: number, bottom: number): number {
  const span = yMax - yMin || 1
  return bottom - ((bottom - top) * (value - yMin)) / span
}

function draw() {
  const element = canvas.value
  if (!element) return
  const rect = element.getBoundingClientRect()
  if (rect.width <= 0 || rect.height <= 0) return
  const ratio = window.devicePixelRatio || 1
  element.width = rect.width * ratio
  element.height = rect.height * ratio
  const ctx = element.getContext('2d')
  if (!ctx) return
  ctx.scale(ratio, ratio)

  const width = rect.width
  const height = rect.height
  const { left, top, bottom, right } = getBounds(width, height)
  const light = themeStore.theme === 'light'
  const gridColor = light ? 'rgba(0, 0, 0, 0.06)' : 'rgba(255, 255, 255, 0.06)'
  const labelColor = light ? '#64748b' : '#94a3b8'
  const axisColor = light ? '#cbd5e1' : '#334155'
  const lineColor = light ? '#0284c7' : '#31c5e7'
  const badColor = light ? '#dc2626' : '#f06473'
  const fillTop = light ? 'rgba(2, 132, 199, 0.16)' : 'rgba(49, 197, 231, 0.18)'
  const fillBottom = light ? 'rgba(2, 132, 199, 0.0)' : 'rgba(49, 197, 231, 0.0)'

  ctx.clearRect(0, 0, width, height)

  const pts = points.value
  if (!pts.length) return

  const { min: yMin, max: yMax } = getYRange()

  // Y grid & labels
  ctx.font = '10.5px SFMono-Regular, Consolas, Menlo, monospace'
  ctx.textAlign = 'right'
  ctx.lineWidth = 1
  for (let i = 0; i <= 4; i++) {
    const frac = i / 4
    const y = top + (bottom - top) * frac
    const val = yMax - (yMax - yMin) * frac
    ctx.strokeStyle = gridColor
    ctx.beginPath()
    ctx.moveTo(left, y)
    ctx.lineTo(right, y)
    ctx.stroke()

    ctx.fillStyle = labelColor
    ctx.fillText(formatValue(val), left - 8, y + 3.5)
  }

  // X axis & ticks
  ctx.strokeStyle = axisColor
  ctx.beginPath()
  ctx.moveTo(left, bottom)
  ctx.lineTo(right, bottom)
  ctx.stroke()

  const tickFractions = pts.length === 1 ? [0.5] : [0, 0.25, 0.5, 0.75, 1]
  for (const frac of tickFractions) {
    const idx = pts.length === 1 ? 0 : Math.min(pts.length - 1, Math.round(frac * (pts.length - 1)))
    const tx = pointX(idx, pts.length, left, right)
    ctx.strokeStyle = axisColor
    ctx.beginPath()
    ctx.moveTo(tx, bottom)
    ctx.lineTo(tx, bottom + 4)
    ctx.stroke()

    ctx.fillStyle = labelColor
    ctx.textAlign = pts.length === 1 ? 'center' : frac === 0 ? 'left' : frac === 1 ? 'right' : 'center'
    ctx.fillText(pts[idx].label, tx, bottom + 16)
  }

  // Area gradient fill
  if (pts.length > 1) {
    const grad = ctx.createLinearGradient(0, top, 0, bottom)
    grad.addColorStop(0, fillTop)
    grad.addColorStop(1, fillBottom)
    ctx.beginPath()
    pts.forEach((p, idx) => {
      const x = pointX(idx, pts.length, left, right)
      const y = pointY(p.value, yMin, yMax, top, bottom)
      if (idx === 0) ctx.moveTo(x, y)
      else ctx.lineTo(x, y)
    })
    ctx.lineTo(pointX(pts.length - 1, pts.length, left, right), bottom)
    ctx.lineTo(pointX(0, pts.length, left, right), bottom)
    ctx.closePath()
    ctx.fillStyle = grad
    ctx.fill()
  }

  // Series line
  ctx.beginPath()
  pts.forEach((p, idx) => {
    const x = pointX(idx, pts.length, left, right)
    const y = pointY(p.value, yMin, yMax, top, bottom)
    if (idx === 0) ctx.moveTo(x, y)
    else ctx.lineTo(x, y)
  })
  ctx.strokeStyle = lineColor
  ctx.lineWidth = 2
  ctx.stroke()

  // Data markers (show all dots when sparse, otherwise highlight bad quality & endpoints)
  const showAllDots = pts.length <= 60
  pts.forEach((p, idx) => {
    const isBad = p.sample.quality !== 'good'
    const isEndpoint = idx === 0 || idx === pts.length - 1
    if (!showAllDots && !isBad && !isEndpoint) return
    const x = pointX(idx, pts.length, left, right)
    const y = pointY(p.value, yMin, yMax, top, bottom)
    ctx.beginPath()
    ctx.arc(x, y, isBad ? 4 : 2.8, 0, Math.PI * 2)
    ctx.fillStyle = isBad ? badColor : lineColor
    ctx.fill()
  })

  // Hover crosshair & ring
  if (hoverIndex.value !== null && hoverIndex.value >= 0 && hoverIndex.value < pts.length) {
    const idx = hoverIndex.value
    const p = pts[idx]
    const hx = pointX(idx, pts.length, left, right)
    const hy = pointY(p.value, yMin, yMax, top, bottom)

    ctx.save()
    ctx.setLineDash([4, 4])
    ctx.strokeStyle = light ? 'rgba(71, 85, 105, 0.45)' : 'rgba(148, 163, 184, 0.45)'
    ctx.lineWidth = 1.2
    ctx.beginPath()
    ctx.moveTo(hx, top)
    ctx.lineTo(hx, bottom)
    ctx.stroke()
    ctx.restore()

    const activeColor = p.sample.quality !== 'good' ? badColor : lineColor
    ctx.beginPath()
    ctx.arc(hx, hy, 5, 0, Math.PI * 2)
    ctx.fillStyle = light ? '#ffffff' : '#0f172a'
    ctx.strokeStyle = activeColor
    ctx.lineWidth = 2.5
    ctx.fill()
    ctx.stroke()
  }
}

function onMouseMove(e: MouseEvent) {
  const element = canvas.value
  const pts = points.value
  if (!element || !pts.length) {
    hoverIndex.value = null
    return
  }
  const rect = element.getBoundingClientRect()
  const x = e.clientX - rect.left
  const y = e.clientY - rect.top
  const { left, right } = getBounds(rect.width, rect.height)
  if (x < left - 12 || x > right + 12) {
    if (hoverIndex.value !== null) {
      hoverIndex.value = null
      draw()
    }
    return
  }
  mousePos.value = { x, y }
  if (pts.length === 1) {
    hoverIndex.value = 0
  } else {
    const clampedX = Math.max(left, Math.min(right, x))
    const ratio = (clampedX - left) / (right - left)
    hoverIndex.value = Math.round(ratio * (pts.length - 1))
  }
  draw()
}

function onMouseLeave() {
  if (hoverIndex.value !== null) {
    hoverIndex.value = null
    draw()
  }
}

watch(
  () => [props.samples, themeStore.theme],
  () => {
    hoverIndex.value = null
    void nextTick(draw)
  },
  { deep: true }
)

onMounted(() => {
  observer = new ResizeObserver(draw)
  if (canvas.value) observer.observe(canvas.value)
  draw()
})

onUnmounted(() => observer?.disconnect())
</script>

<template>
  <div class="history-trend">
    <div v-if="stats" class="trend-summary">
      <span>{{ t('history.stat_min') }}: <b>{{ formatValue(stats.min) }}</b></span>
      <span>{{ t('history.stat_max') }}: <b>{{ formatValue(stats.max) }}</b></span>
      <span>{{ t('history.stat_avg') }}: <b>{{ formatValue(stats.avg) }}</b></span>
      <span>{{ t('history.stat_count') }}: <b>{{ stats.count }}</b></span>
    </div>
    <div v-if="points.length" class="trend-canvas-wrap" @mousemove="onMouseMove" @mouseleave="onMouseLeave">
      <canvas ref="canvas" class="trend-canvas"></canvas>
      <div
        v-if="hoverInfo"
        class="trend-tooltip"
        :class="{ 'is-light': isLight }"
        :style="tooltipStyle"
      >
        <div class="tooltip-header">{{ hoverInfo.time }}</div>
        <div class="tooltip-row">
          <span class="tooltip-label">{{ hoverInfo.name }}</span>
          <span class="tooltip-val">{{ hoverInfo.value }}</span>
        </div>
        <div class="tooltip-row">
          <span class="tooltip-label">{{ t('tags.quality') }}</span>
          <span :class="['tooltip-quality', hoverInfo.quality === 'good' ? 'good' : 'bad']">
            {{ t(hoverInfo.quality === 'good' ? 'tags.quality_good' : 'tags.quality_bad') }}
          </span>
        </div>
        <div v-if="hoverInfo.error" class="tooltip-err">{{ hoverInfo.error }}</div>
      </div>
    </div>
    <div v-else class="trend-empty">{{ t('history.trend_no_numeric') }}</div>
  </div>
</template>

<style scoped>
.history-trend {
  margin-bottom: 12px;
  border: 1px solid var(--line);
  border-radius: 4px;
  background: var(--surface-2);
  padding: 10px 12px;
}
.trend-summary {
  display: flex;
  flex-wrap: wrap;
  gap: 16px;
  margin-bottom: 8px;
  font-size: 12px;
  color: var(--muted);
}
.trend-summary b {
  color: var(--text-strong);
  font-family: var(--mono);
  font-weight: 600;
}
.trend-canvas-wrap {
  position: relative;
  width: 100%;
  height: 220px;
  user-select: none;
}
.trend-canvas {
  width: 100%;
  height: 100%;
  display: block;
  cursor: crosshair;
}
.trend-empty {
  padding: 18px;
  text-align: center;
  color: var(--dim);
  font-size: 12.5px;
}
.trend-tooltip {
  position: absolute;
  pointer-events: none;
  z-index: 20;
  padding: 8px 12px;
  border-radius: 6px;
  background: rgba(15, 23, 42, 0.94);
  border: 1px solid rgba(255, 255, 255, 0.14);
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.45);
  font-size: 11px;
  line-height: 1.45;
  min-width: 160px;
  max-width: 240px;
  color: #f1f5f9;
}
.trend-tooltip.is-light,
:global(html[data-theme='light']) .trend-tooltip {
  background: #ffffff !important;
  border: 1px solid #cbd5e1 !important;
  box-shadow: 0 10px 25px rgba(0, 0, 0, 0.12) !important;
  color: #0f172a !important;
}
.tooltip-header {
  border-bottom: 1px solid rgba(255, 255, 255, 0.1);
  padding-bottom: 4px;
  margin-bottom: 5px;
  font-family: var(--mono);
  font-size: 10.5px;
  color: #94a3b8;
}
.trend-tooltip.is-light .tooltip-header,
:global(html[data-theme='light']) .trend-tooltip .tooltip-header {
  border-bottom: 1px solid #e2e8f0 !important;
  color: #64748b !important;
}
.tooltip-row {
  display: flex;
  justify-content: space-between;
  gap: 12px;
}
.tooltip-label {
  color: #94a3b8;
}
.trend-tooltip.is-light .tooltip-label,
:global(html[data-theme='light']) .trend-tooltip .tooltip-label {
  color: #475569 !important;
}
.tooltip-val {
  font-family: var(--mono);
  font-weight: 600;
  color: #31c5e7;
}
.trend-tooltip.is-light .tooltip-val,
:global(html[data-theme='light']) .trend-tooltip .tooltip-val {
  color: #0284c7 !important;
}
.tooltip-quality.good {
  color: #4ad7a2;
  font-weight: 600;
}
.tooltip-quality.bad {
  color: #f06473;
  font-weight: 600;
}
.trend-tooltip.is-light .tooltip-quality.good,
:global(html[data-theme='light']) .trend-tooltip .tooltip-quality.good {
  color: #059669 !important;
}
.trend-tooltip.is-light .tooltip-quality.bad,
:global(html[data-theme='light']) .trend-tooltip .tooltip-quality.bad {
  color: #dc2626 !important;
}
.tooltip-err {
  margin-top: 4px;
  font-size: 10.5px;
  color: #f06473;
  word-break: break-all;
}
</style>
