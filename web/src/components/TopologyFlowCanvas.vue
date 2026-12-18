<script setup lang="ts">
import { nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useThemeStore } from '@/stores/theme'

type TopologyLink = {
  from: string
  to: string
  status?: 'healthy' | 'warning' | 'critical'
}

const props = defineProps<{ links: TopologyLink[] }>()
const themeStore = useThemeStore()
const canvas = ref<HTMLCanvasElement>()
let observer: ResizeObserver | undefined
let frame = 0
let canvasWidth = 0
let canvasHeight = 0
let dpr = 1

function getCssColor(name: string): string {
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim() || '#31c5e7'
}

function nodeRect(board: DOMRect, id: string) {
  const node = canvas.value
    ?.parentElement
    ?.querySelector<HTMLElement>(`[data-topology-node="${CSS.escape(id)}"]`)
  if (!node) return undefined
  const rect = node.getBoundingClientRect()
  return {
    left: rect.left - board.left,
    right: rect.right - board.left,
    top: rect.top - board.top,
    bottom: rect.bottom - board.top,
    y: rect.top - board.top + rect.height / 2
  }
}

function syncCanvasSize() {
  const element = canvas.value
  if (!element) return
  const rect = element.getBoundingClientRect()
  const nextDpr = window.devicePixelRatio || 1
  const nextW = Math.max(0, Math.round(rect.width * nextDpr))
  const nextH = Math.max(0, Math.round(rect.height * nextDpr))
  if (element.width !== nextW || element.height !== nextH) {
    element.width = nextW
    element.height = nextH
  }
  canvasWidth = rect.width
  canvasHeight = rect.height
  dpr = nextDpr
}

function scheduleDraw() {
  syncCanvasSize()
  if (!document.hidden && frame === 0) {
    animate()
  }
}

function draw() {
  const element = canvas.value
  if (!element || document.hidden) return
  if (canvasWidth === 0 || canvasHeight === 0) {
    syncCanvasSize()
  }
  if (canvasWidth === 0 || canvasHeight === 0) return
  const context = element.getContext('2d')
  if (!context) return
  context.setTransform(dpr, 0, 0, dpr, 0, 0)
  context.clearRect(0, 0, canvasWidth, canvasHeight)

  const board = element.parentElement?.getBoundingClientRect()
  if (!board) return

  // 根据当前毫秒时间计算流光位移量和呼吸闪烁不透明度值
  const now = Date.now()
  const flowOffset = (now / 35) % 20
  const pulseOpacity = 0.35 + 0.65 * Math.sin(now / 150) // 警告快速呼吸闪烁

  for (const link of props.links) {
    const from = nodeRect(board, link.from)
    const to = nodeRect(board, link.to)
    if (!from || !to) continue

    const isLight = themeStore.theme === 'light'
    const color = link.status === 'critical'
      ? getCssColor('--red')
      : link.status === 'warning'
        ? getCssColor('--amber')
        : link.status === 'healthy'
          ? getCssColor('--cyan')
          : (isLight ? '#475569' : '#94a3b8') // 静态线颜色明显反转（Light用深灰对比，Dark用浅灰对比）

    const startX = from.right
    const endX = to.left
    const gap = Math.max(18, Math.min(60, (endX - startX) * .42))

    if (!link.status) {
      // 1. 静态归属连线：精致虚线 + 端部圆点（表达能力规范/从属关系，无数据流动感）
      const attrColor = isLight ? 'rgba(100, 116, 139, 0.65)' : 'rgba(148, 163, 184, 0.45)'
      context.strokeStyle = attrColor
      context.fillStyle = attrColor
      context.shadowBlur = 0
      context.lineWidth = 1.6
      context.globalAlpha = 1
      context.setLineDash([4, 4])
      context.beginPath()
      context.moveTo(startX, from.y)
      context.bezierCurveTo(startX + gap, from.y, endX - gap, to.y, endX, to.y)
      context.stroke()
      context.setLineDash([]) // 重置虚线

      // 归属端部使用小圆点锚点替代箭头，去除流动误解
      context.beginPath()
      context.arc(endX, to.y, 3.2, 0, Math.PI * 2)
      context.fill()
    } else {
      // 2. 实时流转链路 (健康/警告/异常)：动态流光与方向箭头
      context.strokeStyle = color
      context.fillStyle = color
      context.shadowColor = color

      if (link.status === 'healthy') {
        // 健康通道：半透明底层实线 + 流动高亮虚线
        context.lineWidth = 2.0
        context.shadowBlur = isLight ? 0 : 3
        context.globalAlpha = isLight ? 0.4 : 0.3
        context.beginPath()
        context.moveTo(startX, from.y)
        context.bezierCurveTo(startX + gap, from.y, endX - gap, to.y, endX, to.y)
        context.stroke()

        // 动态流光粒子
        context.lineWidth = 2.8
        context.shadowBlur = isLight ? 0 : 8
        context.globalAlpha = isLight ? 0.95 : 0.9
        context.setLineDash([6, 5])
        context.lineDashOffset = -flowOffset
        context.stroke()
        context.setLineDash([])
      } else {
        // 故障/警告通道：高频呼吸警示
        context.lineWidth = 3.2
        context.shadowBlur = isLight ? 0 : 10
        context.globalAlpha = Math.max(0.35, pulseOpacity)
        context.beginPath()
        context.moveTo(startX, from.y)
        context.bezierCurveTo(startX + gap, from.y, endX - gap, to.y, endX, to.y)
        context.stroke()
      }

      // 绘制实时流向端部三角形箭头
      context.globalAlpha = link.status === 'healthy' ? (isLight ? 0.95 : 0.9) : Math.max(0.35, pulseOpacity)
      context.shadowBlur = 0
      context.beginPath()
      context.moveTo(endX, to.y)
      context.lineTo(endX - 8, to.y - 5)
      context.lineTo(endX - 8, to.y + 5)
      context.closePath()
      context.fill()
    }
  }
}

// 动画循环渲染（页面隐藏时暂停以节省 CPU）
function animate() {
  if (document.hidden) {
    frame = 0
    return
  }
  draw()
  frame = window.requestAnimationFrame(animate)
}

function onVisibilityChange() {
  if (document.hidden) {
    if (frame) {
      window.cancelAnimationFrame(frame)
      frame = 0
    }
    return
  }
  syncCanvasSize()
  if (frame === 0) animate()
}

watch(() => props.links, () => { nextTick(scheduleDraw) }, { deep: true })
watch(() => themeStore.theme, () => { nextTick(scheduleDraw) })

onMounted(() => {
  syncCanvasSize()
  observer = new ResizeObserver(scheduleDraw)
  if (canvas.value?.parentElement) observer.observe(canvas.value.parentElement)
  document.addEventListener('visibilitychange', onVisibilityChange)
  if (!document.hidden) animate()
})

onUnmounted(() => {
  if (frame) window.cancelAnimationFrame(frame)
  frame = 0
  document.removeEventListener('visibilitychange', onVisibilityChange)
  observer?.disconnect()
})
</script>

<template><canvas ref="canvas"></canvas></template>

<style scoped>
canvas { position: absolute; inset: 0; width: 100%; height: 100%; pointer-events: none; opacity: .55; }
:global(html[data-theme='light']) canvas { opacity: .82; }
</style>
