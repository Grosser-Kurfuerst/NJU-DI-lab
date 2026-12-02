<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import * as pdfjsLib from 'pdfjs-dist'
import workerUrl from 'pdfjs-dist/build/pdf.worker.min.mjs?url'
import { errorMessage } from '@/api/http'

pdfjsLib.GlobalWorkerOptions.workerSrc = workerUrl

const props = defineProps<{ pdfUrl: string }>()
const canvas = ref<HTMLCanvasElement | null>(null)
const pageCount = ref(0)
const pageNumber = ref(1)
const scale = ref(1.2)
const loading = ref(false)

let document: pdfjsLib.PDFDocumentProxy | null = null
let renderTask: pdfjsLib.RenderTask | null = null
let loadSeq = 0
let renderSeq = 0

async function load() {
  const seq = ++loadSeq
  renderSeq++
  loading.value = true
  renderTask?.cancel()
  const previous = document
  document = null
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
    document = next
    pageCount.value = next.numPages
    pageNumber.value = 1
    await renderPage()
  } catch (error) {
    if (seq === loadSeq) ElMessage.error(errorMessage(error))
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

async function renderPage() {
  const seq = ++renderSeq
  const doc = document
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
  const viewport = page.getViewport({ scale: scale.value })
  canvas.value.width = viewport.width
  canvas.value.height = viewport.height
  renderTask?.cancel()
  const task = page.render({ canvasContext: canvas.value.getContext('2d')!, viewport })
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

function prevPage() {
  if (pageNumber.value > 1) {
    pageNumber.value--
    void renderPage()
  }
}

function nextPage() {
  if (pageNumber.value < pageCount.value) {
    pageNumber.value++
    void renderPage()
  }
}

function zoom(delta: number) {
  scale.value = Math.min(4, Math.max(0.4, Number((scale.value + delta).toFixed(1))))
  void renderPage()
}

function fitWidth() {
  if (!canvas.value) return
  scale.value = Math.min(4, Math.max(0.4, canvas.value.parentElement!.clientWidth / canvas.value.width * scale.value))
  void renderPage()
}

watch(() => props.pdfUrl, load, { immediate: true })
onBeforeUnmount(async () => {
  loadSeq++
  renderSeq++
  renderTask?.cancel()
  await document?.destroy()
})
</script>

<template>
  <div class="pdf-viewer" v-loading="loading">
    <div class="toolbar">
      <el-button size="small" :disabled="pageNumber <= 1" @click="prevPage">上一页</el-button>
      <span class="page">{{ pageNumber }} / {{ pageCount }}</span>
      <el-button size="small" :disabled="pageNumber >= pageCount" @click="nextPage">下一页</el-button>
      <el-button size="small" @click="zoom(-0.2)">缩小</el-button>
      <el-button size="small" @click="zoom(0.2)">放大</el-button>
      <el-button size="small" @click="fitWidth">适应宽度</el-button>
    </div>
    <div class="canvas-wrap">
      <canvas ref="canvas" />
    </div>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 10px;
}
.page {
  font-size: 13px;
  color: var(--el-text-color-secondary);
}
.canvas-wrap {
  overflow: auto;
  text-align: center;
  background: #f5f5f5;
  padding: 12px;
}
canvas {
  max-width: 100%;
}
</style>
