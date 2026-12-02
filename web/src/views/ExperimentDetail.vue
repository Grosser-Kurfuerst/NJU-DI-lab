<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import DataSourceCard from '@/components/DataSourceCard.vue'
import MarkdownViewer from '@/components/MarkdownViewer.vue'
import PdfViewer from '@/components/PdfViewer.vue'
import { datasourceStatus, downloadAttachment, getExperiment } from '@/api/experiment'
import { errorMessage } from '@/api/http'
import type { DataSourceStatus, ExperimentDetail } from '@/api/types'

const route = useRoute()
const router = useRouter()
const id = Number(route.params.id)
const detail = ref<ExperimentDetail | null>(null)
const status = ref<DataSourceStatus | null>(null)
const tab = ref<'markdown' | 'pdf'>('markdown')
const downloading = ref(false)
const downloadProgress = ref(0)

let timer: number | undefined
let disposed = false
let activeDownload: { abort: () => void } | null = null

async function refreshStatus() {
  try {
    status.value = await datasourceStatus()
  } catch {
    // 探活状态请求失败不阻塞文档阅读。
  }
}

async function download() {
  downloading.value = true
  downloadProgress.value = 0
  const handle = downloadAttachment(id, (percent) => (downloadProgress.value = percent))
  activeDownload = handle
  try {
    await handle.promise
    if (!disposed) ElMessage.success('附件下载完成')
  } catch (error) {
    if (!disposed) ElMessage.error(errorMessage(error))
  } finally {
    downloading.value = false
    activeDownload = null
  }
}

onMounted(async () => {
  try {
    detail.value = await getExperiment(id)
    if (detail.value.has_pdf) tab.value = 'pdf'
  } catch (error) {
    ElMessage.error(errorMessage(error))
  }
  if (disposed) return
  await refreshStatus()
  if (disposed) return
  timer = window.setInterval(refreshStatus, 30000)
})

onBeforeUnmount(() => {
  disposed = true
  if (timer) window.clearInterval(timer)
  activeDownload?.abort()
})
</script>

<template>
  <div v-if="detail">
    <div class="toolbar">
      <el-button text @click="router.back()">返回</el-button>
      <h2>{{ detail.title }}</h2>
      <el-tag v-if="detail.archived" type="info">归档</el-tag>
    </div>
    <div class="meta">
      <el-tag>{{ detail.category }}</el-tag>
      <el-tag type="warning">{{ detail.eval_mode }}</el-tag>
      <span>自动 {{ detail.auto_max_score }} + 人工 {{ detail.manual_max_score }}</span>
      <span v-if="detail.score_cap">封顶 {{ detail.score_cap }}</span>
      <span>截止：{{ detail.deadline ? new Date(detail.deadline).toLocaleString() : '未设置' }}</span>
    </div>

    <DataSourceCard :status="status" />

    <el-card shadow="never">
      <el-tabs v-model="tab">
        <el-tab-pane label="Markdown 文档" name="markdown">
          <MarkdownViewer :content="detail.markdown_content" />
        </el-tab-pane>
        <el-tab-pane v-if="detail.has_pdf" label="PDF 文档" name="pdf">
          <PdfViewer :pdf-url="`/api/experiments/${detail.id}/pdf`" />
        </el-tab-pane>
      </el-tabs>
    </el-card>

    <el-card v-if="detail.has_attachment" shadow="never" class="attachment">
      <div class="attachment-row">
        <span>附件：{{ detail.attachment_filename }}</span>
        <el-button type="primary" :loading="downloading" @click="download">带鉴权下载</el-button>
      </div>
      <el-progress v-if="downloading" :percentage="downloadProgress" />
    </el-card>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: center;
  gap: 12px;
}
.meta {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 16px;
  color: var(--el-text-color-secondary);
  font-size: 13px;
}
.attachment {
  margin-top: 16px;
}
.attachment-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
</style>
