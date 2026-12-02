<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { ArrowLeft, ArrowRight, FullScreen, ZoomIn, ZoomOut } from '@element-plus/icons-vue'
import * as pdfjsLib from 'pdfjs-dist'
import workerUrl from 'pdfjs-dist/build/pdf.worker.min.mjs?url'
import { errorMessage } from '@/api/http'

pdfjsLib.GlobalWorkerOptions.workerSrc = workerUrl

const props = defineProps<{ pdfUrl: string }>()
const canvas = ref<HTMLCanvasElement | null>(null)
const canvasWrap = ref<HTMLElement | null>(null)
const pageCount = ref(0)
const pageNumber = ref(1)
const pageInput = ref(1)
const scale = ref(1.2)
const loading = ref(false)

let pdfDoc: pdfjsLib.PDFDocumentProxy | null = null
let renderTask: pdfjsLib.RenderTask | null = null
let basePageWidth = 0
let loadSeq = 0
let renderSeq = 0

const scalePercent = computed(() => Math.round(scale.value * 100))

async function load() {
  const seq = ++loadSeq
  renderSeq++
  loading.value = true
  renderTask?.cancel()
  const previous = pdfDoc
  pdfDoc = null
  basePageWidth = 0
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
    await renderPage()
  } catch (error) {
    if (seq === loadSeq) ElMessage.error(errorMessage(error))
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

async function renderPage() {
  const seq = ++renderSeq
  const doc = pdfDoc
  if (!doc || !canvas.value) return
  let page: pdfjsLib.PDFPageProxy
  try {
    page = await doc.getPage(pageNumber.value)
  } catch (error) {
    if (seq === renderSeq && error instanceof Error && error.name !== 'RenderingCancelledException') {
      ElMessage.error(errorMessage(error))
    }
    return
  }
  if (seq !== renderSeq) return
  basePageWidth = page.getViewport({ scale: 1 }).width
  const viewport = page.getViewport({ scale: scale.value })
  const dpr = window.devicePixelRatio || 1
  canvas.value.width = Math.floor(viewport.width * dpr)
  canvas.value.height = Math.floor(viewport.height * dpr)
  canvas.value.style.width = `${Math.floor(viewport.width)}px`
  canvas.value.style.height = `${Math.floor(viewport.height)}px`

  const ctx = canvas.value.getContext('2d')!
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0)

  renderTask?.cancel()
  const task = page.render({ canvasContext: ctx, viewport })
  renderTask = task
  try {
    await task.promise
  } catch (error) {
    const name = error instanceof Error ? error.name : ''
    if (name !== 'RenderingCancelledException' && seq === renderSeq) {
      ElMessage.error(errorMessage(error))
    }
  }
}

function goToPage(target: number) {
  if (pageCount.value <= 0) return
  const clamped = Math.min(pageCount.value, Math.max(1, Math.trunc(target || 1)))
  pageInput.value = clamped
  if (clamped !== pageNumber.value) {
    pageNumber.value = clamped
    void renderPage()
  }
}

function prevPage() {
  goToPage(pageNumber.value - 1)
}

function nextPage() {
  goToPage(pageNumber.value + 1)
}

function zoom(delta: number) {
  scale.value = Math.min(3.5, Math.max(0.5, Number((scale.value + delta).toFixed(2))))
  void renderPage()
}

function fitWidth() {
  if (!canvasWrap.value || basePageWidth <= 0) return
  const style = window.getComputedStyle(canvasWrap.value)
  const padX = (parseFloat(style.paddingLeft) || 0) + (parseFloat(style.paddingRight) || 0)
  const available = Math.max(240, canvasWrap.value.clientWidth - padX - 8)
  scale.value = Math.min(3.5, Math.max(0.5, Number((available / basePageWidth).toFixed(2))))
  void renderPage()
}

watch(() => props.pdfUrl, load, { immediate: true })

onBeforeUnmount(async () => {
  loadSeq++
  renderSeq++
  renderTask?.cancel()
  await pdfDoc?.destroy()
})
</script>

<template>
  <div class="pdf-viewer" v-loading="loading">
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

    <div ref="canvasWrap" class="canvas-wrap">
      <canvas ref="canvas" class="pdf-canvas" />
    </div>
  </div>
</template>

<style scoped>
.pdf-viewer {
  border: 1px solid var(--line-subtle);
  border-radius: var(--radius-md);
  overflow: hidden;
  background: #ffffff;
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
  background: #e2e8f0;
  padding: 20px;
}

.pdf-canvas {
  display: block;
  margin: 0 auto;
  background: #ffffff;
  border-radius: 4px;
  box-shadow: 0 8px 24px rgba(15, 23, 42, 0.14);
}
</style>
