<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { ArrowLeft, ArrowRight, FullScreen, ZoomIn, ZoomOut } from '@element-plus/icons-vue'
import * as pdfjsLib from 'pdfjs-dist'
import workerUrl from 'pdfjs-dist/build/pdf.worker.min.mjs?url'
import { errorMessage } from '@/api/http'

pdfjsLib.GlobalWorkerOptions.workerSrc = workerUrl

const props = withDefaults(
  defineProps<{
    pdfUrl: string
    /** 填充父容器剩余高度（批阅页使用）；默认保持详情页的限高滚动布局。 */
    fill?: boolean
  }>(),
  { fill: false },
)

const viewMode = ref<'single' | 'scroll'>('single')
const singleCanvas = ref<HTMLCanvasElement | null>(null)
const canvasWrap = ref<HTMLElement | null>(null)
const pageCount = ref(0)
const pageNumber = ref(1)
const pageInput = ref(1)
const scale = ref(1.2)
const loading = ref(false)
const basePageWidth = ref(595)
const basePageHeight = ref(842)

let pdfDoc: pdfjsLib.PDFDocumentProxy | null = null
let singleTask: pdfjsLib.RenderTask | null = null
let loadSeq = 0
let renderEpoch = 0
let observer: IntersectionObserver | null = null
let scrollRaf = 0

const slotEls = new Map<number, HTMLElement>()
const canvasEls = new Map<number, HTMLCanvasElement>()
const scrollTasks = new Map<number, pdfjsLib.RenderTask>()
const renderedScale = new Map<number, number>()

const scalePercent = computed(() => Math.round(scale.value * 100))
const pageNumbers = computed(() => Array.from({ length: pageCount.value }, (_, i) => i + 1))
const placeholderStyle = computed(() => ({
  minWidth: `${Math.floor(basePageWidth.value * scale.value)}px`,
  minHeight: `${Math.floor(basePageHeight.value * scale.value)}px`,
}))

function setSlotRef(page: number, el: unknown) {
  if (el instanceof HTMLElement) {
    slotEls.set(page, el)
  } else {
    slotEls.delete(page)
  }
}

function setCanvasRef(page: number, el: unknown) {
  if (el instanceof HTMLCanvasElement) {
    canvasEls.set(page, el)
  } else {
    canvasEls.delete(page)
  }
}

function cancelAllRenders() {
  renderEpoch++
  singleTask?.cancel()
  singleTask = null
  for (const task of scrollTasks.values()) task.cancel()
  scrollTasks.clear()
  renderedScale.clear()
}

function disconnectObserver() {
  observer?.disconnect()
  observer = null
}

async function renderToCanvas(pageIdx: number, canvas: HTMLCanvasElement, epoch: number, isScroll: boolean) {
  const doc = pdfDoc
  if (!doc) return
  let page: pdfjsLib.PDFPageProxy
  try {
    page = await doc.getPage(pageIdx)
  } catch (error) {
    if (epoch === renderEpoch && error instanceof Error && error.name !== 'RenderingCancelledException') {
      ElMessage.error(errorMessage(error))
    }
    return
  }
  if (epoch !== renderEpoch) return

  const baseVp = page.getViewport({ scale: 1 })
  if (pageIdx === 1) {
    basePageWidth.value = baseVp.width
    basePageHeight.value = baseVp.height
  }

  const targetScale = scale.value
  const viewport = page.getViewport({ scale: targetScale })
  const dpr = window.devicePixelRatio || 1
  canvas.width = Math.floor(viewport.width * dpr)
  canvas.height = Math.floor(viewport.height * dpr)
  canvas.style.width = `${Math.floor(viewport.width)}px`
  canvas.style.height = `${Math.floor(viewport.height)}px`

  const ctx = canvas.getContext('2d')!
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0)

  if (isScroll) {
    scrollTasks.get(pageIdx)?.cancel()
  } else {
    singleTask?.cancel()
  }

  const task = page.render({ canvasContext: ctx, viewport })
  if (isScroll) {
    scrollTasks.set(pageIdx, task)
  } else {
    singleTask = task
  }

  try {
    await task.promise
    if (epoch === renderEpoch && isScroll) {
      renderedScale.set(pageIdx, targetScale)
    }
  } catch (error) {
    const name = error instanceof Error ? error.name : ''
    if (name !== 'RenderingCancelledException' && epoch === renderEpoch) {
      ElMessage.error(errorMessage(error))
    }
  } finally {
    if (isScroll && scrollTasks.get(pageIdx) === task) {
      scrollTasks.delete(pageIdx)
    }
  }
}

async function renderSingle() {
  if (!singleCanvas.value || !pdfDoc) return
  const epoch = ++renderEpoch
  await renderToCanvas(pageNumber.value, singleCanvas.value, epoch, false)
}

async function setupScrollMode(scrollToCurrent: boolean) {
  disconnectObserver()
  cancelAllRenders()
  if (!pdfDoc || pageCount.value === 0) return

  await nextTick()
  const root = canvasWrap.value
  if (!root) return

  if (scrollToCurrent) {
    const slot = slotEls.get(pageNumber.value)
    slot?.scrollIntoView({ behavior: 'auto', block: 'start' })
  }

  const epoch = renderEpoch
  observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue
        const p = Number((entry.target as HTMLElement).dataset.page)
        if (!p || renderedScale.get(p) === scale.value || scrollTasks.has(p)) continue
        const canvas = canvasEls.get(p)
        if (canvas) {
          void renderToCanvas(p, canvas, epoch, true)
        }
      }
    },
    { root, rootMargin: '450px 0px', threshold: 0.01 },
  )

  for (const el of slotEls.values()) {
    observer.observe(el)
  }
}

function handleScroll() {
  if (viewMode.value !== 'scroll' || scrollRaf) return
  scrollRaf = window.requestAnimationFrame(() => {
    scrollRaf = 0
    const root = canvasWrap.value
    if (!root) return
    const rootRect = root.getBoundingClientRect()
    const anchor = rootRect.top + rootRect.height * 0.25
    let bestPage = pageNumber.value
    let bestDist = Infinity
    for (const [p, el] of slotEls.entries()) {
      const rect = el.getBoundingClientRect()
      const dist = Math.abs(rect.top - anchor)
      if (dist < bestDist) {
        bestDist = dist
        bestPage = p
      }
    }
    if (bestPage !== pageNumber.value) {
      pageNumber.value = bestPage
      pageInput.value = bestPage
    }
  })
}

async function load() {
  const seq = ++loadSeq
  disconnectObserver()
  cancelAllRenders()
  loading.value = true
  const previous = pdfDoc
  pdfDoc = null
  if (previous) await previous.destroy()
  try {
    const token = localStorage.getItem('token') || ''
    const next = await pdfjsLib.getDocument({
      url: props.pdfUrl,
      httpHeaders: { Authorization: `Bearer ${token}` },
      disableAutoFetch: true,
      disableStream: true,
    }).promise
    if (seq !== loadSeq) {
      await next.destroy()
      return
    }
    pdfDoc = next
    pageCount.value = next.numPages
    pageNumber.value = 1
    pageInput.value = 1

    const firstPage = await next.getPage(1)
    if (seq !== loadSeq) return
    const baseVp = firstPage.getViewport({ scale: 1 })
    basePageWidth.value = baseVp.width
    basePageHeight.value = baseVp.height

    if (viewMode.value === 'scroll') {
      await setupScrollMode(false)
    } else {
      await nextTick()
      await renderSingle()
    }
  } catch (error) {
    if (seq === loadSeq) ElMessage.error(errorMessage(error))
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

function goToPage(target: number) {
  if (pageCount.value <= 0) return
  const clamped = Math.min(pageCount.value, Math.max(1, Math.trunc(target || 1)))
  pageInput.value = clamped
  pageNumber.value = clamped
  if (viewMode.value === 'scroll') {
    slotEls.get(clamped)?.scrollIntoView({ behavior: 'smooth', block: 'start' })
  } else {
    void renderSingle()
  }
}

function prevPage() {
  goToPage(pageNumber.value - 1)
}

function nextPage() {
  goToPage(pageNumber.value + 1)
}

function applyZoom(nextScale: number) {
  scale.value = Math.min(3.5, Math.max(0.5, Number(nextScale.toFixed(2))))
  if (viewMode.value === 'scroll') {
    void setupScrollMode(true)
  } else {
    void renderSingle()
  }
}

function zoom(delta: number) {
  applyZoom(scale.value + delta)
}

function fitWidth() {
  if (!canvasWrap.value || basePageWidth.value <= 0) return
  const style = window.getComputedStyle(canvasWrap.value)
  const padX = (parseFloat(style.paddingLeft) || 0) + (parseFloat(style.paddingRight) || 0)
  const available = Math.max(240, canvasWrap.value.clientWidth - padX - 8)
  applyZoom(available / basePageWidth.value)
}

function switchMode(mode: 'single' | 'scroll') {
  if (viewMode.value === mode) return
  viewMode.value = mode
  if (mode === 'scroll') {
    void setupScrollMode(true)
  } else {
    disconnectObserver()
    cancelAllRenders()
    void nextTick().then(() => renderSingle())
  }
}

watch(() => props.pdfUrl, load, { immediate: true })

onBeforeUnmount(async () => {
  loadSeq++
  if (scrollRaf) window.cancelAnimationFrame(scrollRaf)
  disconnectObserver()
  cancelAllRenders()
  await pdfDoc?.destroy()
})
</script>

<template>
  <div class="pdf-viewer" :class="{ fill }" v-loading="loading">
    <div class="toolbar">
      <div class="tool-group">
        <el-button size="small" :disabled="pageNumber <= 1" @click="prevPage">
          <el-icon><ArrowLeft /></el-icon>
          <span>上一页</span>
        </el-button>
        <div class="jump-box">
          <el-input-number
            v-model="pageInput"
            size="small"
            :min="1"
            :max="Math.max(1, pageCount)"
            :controls="false"
            class="page-input"
            aria-label="跳转页码"
            @change="(val: number | undefined) => val !== undefined && goToPage(val)"
            @keyup.enter="goToPage(pageInput)"
          />
          <span class="page-total tabular">/ {{ pageCount }}</span>
        </div>
        <el-button size="small" :disabled="pageNumber >= pageCount" @click="nextPage">
          <span>下一页</span>
          <el-icon><ArrowRight /></el-icon>
        </el-button>
      </div>

      <div class="tool-group">
        <div class="mode-toggle" role="group" aria-label="阅读模式">
          <button
            type="button"
            class="mode-btn"
            :class="{ active: viewMode === 'single' }"
            @click="switchMode('single')"
          >
            单页翻页
          </button>
          <button
            type="button"
            class="mode-btn"
            :class="{ active: viewMode === 'scroll' }"
            @click="switchMode('scroll')"
          >
            连续滚动
          </button>
        </div>

        <el-button size="small" :disabled="scale <= 0.5" @click="zoom(-0.2)">
          <el-icon><ZoomOut /></el-icon>
        </el-button>
        <span class="scale-badge mono tabular">{{ scalePercent }}%</span>
        <el-button size="small" :disabled="scale >= 3.5" @click="zoom(0.2)">
          <el-icon><ZoomIn /></el-icon>
        </el-button>
        <el-button size="small" @click="fitWidth">
          <el-icon><FullScreen /></el-icon>
          <span>适应宽度</span>
        </el-button>
      </div>
    </div>

    <div ref="canvasWrap" class="canvas-wrap" @scroll.passive="handleScroll">
      <canvas v-if="viewMode === 'single'" ref="singleCanvas" class="pdf-canvas" />
      <div v-else class="scroll-stack">
        <div
          v-for="p in pageNumbers"
          :key="p"
          :ref="(el) => setSlotRef(p, el)"
          :data-page="p"
          class="page-slot"
          :style="placeholderStyle"
        >
          <canvas :ref="(el) => setCanvasRef(p, el)" class="pdf-canvas" />
          <div class="page-caption mono tabular">第 {{ p }} / {{ pageCount }} 页</div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.pdf-viewer {
  display: flex;
  flex-direction: column;
  min-height: 0;
  border: 1px solid var(--line-subtle);
  border-radius: var(--radius-md);
  overflow: hidden;
  background: #ffffff;
}

/* 填充模式：由父级 Flex 决定高度，工具条固定、仅 PDF 内容区滚动。 */
.pdf-viewer.fill {
  flex: 1;
  min-height: 0;
}

.pdf-viewer.fill .toolbar {
  flex-shrink: 0;
}

.pdf-viewer.fill .canvas-wrap {
  flex: 1;
  min-height: 0;
  max-height: none;
}

.toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  padding: 10px 14px;
  background: var(--surface-subtle);
  border-bottom: 1px solid var(--line-subtle);
}

.tool-group {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.mode-toggle {
  display: inline-flex;
  padding: 2px;
  border-radius: 7px;
  background: var(--surface-muted);
  border: 1px solid var(--line-subtle);
  margin-right: 4px;
}

.mode-btn {
  border: none;
  background: transparent;
  padding: 3px 10px;
  border-radius: 5px;
  font-size: 12px;
  font-weight: 600;
  color: var(--ink-secondary);
  cursor: pointer;
  transition: all 0.15s ease;
}

.mode-btn.active {
  background: #ffffff;
  color: var(--nju-purple);
  box-shadow: var(--shadow-xs);
}

.jump-box {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.page-input {
  width: 58px;
}

.page-input :deep(.el-input__inner) {
  text-align: center;
  font-variant-numeric: tabular-nums;
}

.page-total {
  font-size: 13px;
  color: var(--ink-muted);
}

.scale-badge {
  min-width: 52px;
  text-align: center;
  font-size: 12.5px;
  font-weight: 600;
  color: var(--ink-secondary);
}

.canvas-wrap {
  overflow: auto;
  max-height: 76vh;
  min-height: 0;
  background: #e2e8f0;
  padding: 20px;
}

.scroll-stack {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 18px;
}

.pdf-viewer.fill .scroll-stack {
  align-items: safe center;
}

.page-slot {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
}

.page-caption {
  font-size: 11.5px;
  color: var(--ink-muted);
}

.pdf-canvas {
  display: block;
  margin: 0 auto;
  background: #ffffff;
  border-radius: 4px;
  box-shadow: 0 8px 24px rgba(15, 23, 42, 0.14);
}
</style>
