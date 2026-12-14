<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { ArrowLeft, Clock, Document, Download, FolderOpened, Reading, UploadFilled } from '@element-plus/icons-vue'
import DataSourceCard from '@/components/DataSourceCard.vue'
import SubmitDialog from '@/components/SubmitDialog.vue'
import MarkdownViewer from '@/components/MarkdownViewer.vue'
import PdfViewer from '@/components/PdfViewer.vue'
import { datasourceStatus, downloadAttachment, getExperiment } from '@/api/experiment'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { useAuthStore } from '@/stores/auth'
import type { DataSourceStatus, ExperimentDetail } from '@/api/types'

const route = useRoute()
const router = useRouter()
const id = Number(route.params.id)
const detail = ref<ExperimentDetail | null>(null)
const auth = useAuthStore()
const loading = ref(true)
const submitVisible = ref(false)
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
    if (!disposed && !isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    downloading.value = false
    activeDownload = null
  }
}

function formatTime(value: string | null) {
  if (!value) return '未设置'
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}

onMounted(async () => {
  loading.value = true
  try {
    detail.value = await getExperiment(id)
    if (detail.value.has_pdf && !detail.value.markdown_content.trim()) {
      tab.value = 'pdf'
    }
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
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
  <div v-loading="loading">
    <div class="crumb">
      <el-button text @click="router.push('/experiments')">
        <el-icon><ArrowLeft /></el-icon>
        <span>返回实验大厅</span>
      </el-button>
    </div>

    <template v-if="detail">
      <header class="detail-hero surface-card">
        <div class="hero-top">
          <div class="hero-badges">
            <el-tag effect="light">{{ detail.category }}</el-tag>
            <el-tag type="warning" effect="light">{{ detail.eval_mode }}</el-tag>
            <el-tag v-if="detail.archived" type="info" effect="plain">已归档</el-tag>
          </div>
          <div class="hero-deadline tabular">
            <el-icon><Clock /></el-icon>
            <span>截止：{{ formatTime(detail.deadline) }}</span>
          </div>
        </div>

        <h1 class="detail-title">{{ detail.title }}</h1>
        <p v-if="detail.description" class="detail-desc">{{ detail.description }}</p>

        <div class="hero-actions">
          <el-button
            v-if="!auth.isStaff && detail.submission_spec && !detail.archived"
            type="primary"
            :icon="UploadFilled"
            @click="submitVisible = true"
          >
            提交作业
          </el-button>
          <el-button
            v-if="!auth.isStaff && !detail.archived"
            plain
            @click="router.push({ path: '/submissions', query: { experiment_id: String(detail.id) } })"
          >
            查看本组提交
          </el-button>
          <el-button
            v-if="auth.isStaff"
            type="primary"
            plain
            @click="router.push(`/admin/experiments/${detail.id}/submissions`)"
          >
            批阅与成绩
          </el-button>
        </div>

        <div class="score-bar tabular">
          <div class="score-item">
            <span class="score-k">自动评测满分</span>
            <span class="score-v">{{ detail.auto_max_score }}</span>
          </div>
          <div class="score-item">
            <span class="score-k">人工批阅满分</span>
            <span class="score-v">{{ detail.manual_max_score }}</span>
          </div>
          <div v-if="detail.score_cap" class="score-item">
            <span class="score-k">总分封顶</span>
            <span class="score-v">{{ detail.score_cap }}</span>
          </div>
        </div>
      </header>

      <SubmitDialog
        v-if="detail.submission_spec"
        v-model="submitVisible"
        :experiment="detail"
        @submitted="submitVisible = false"
      />

      <DataSourceCard :status="status" />

      <section v-if="detail.has_attachment" class="attachment-bar surface-card">
        <div class="attachment-row">
          <div class="attachment-info">
            <span class="attachment-icon"><el-icon><FolderOpened /></el-icon></span>
            <div>
              <div class="attachment-label">实验配套附件</div>
              <div class="attachment-name mono">{{ detail.attachment_filename }}</div>
            </div>
          </div>
          <el-button type="primary" :loading="downloading" @click="download">
            <el-icon><Download /></el-icon>
            <span>带鉴权下载</span>
          </el-button>
        </div>
        <el-progress v-if="downloading" :percentage="downloadProgress" :stroke-width="6" class="dl-progress" />
      </section>

      <section class="reader-card surface-card">
        <div class="reader-head">
          <div class="tab-switch" role="tablist">
            <button
              type="button"
              role="tab"
              :aria-selected="tab === 'markdown'"
              class="tab-btn"
              :class="{ active: tab === 'markdown' }"
              @click="tab = 'markdown'"
            >
              <el-icon><Reading /></el-icon>
              <span>Markdown 实验指导</span>
            </button>
            <button
              v-if="detail.has_pdf"
              type="button"
              role="tab"
              :aria-selected="tab === 'pdf'"
              class="tab-btn"
              :class="{ active: tab === 'pdf' }"
              @click="tab = 'pdf'"
            >
              <el-icon><Document /></el-icon>
              <span>PDF 文档</span>
              <span v-if="detail.pdf_filename" class="pdf-name">{{ detail.pdf_filename }}</span>
            </button>
          </div>
        </div>

        <div class="reader-body">
          <div v-show="tab === 'markdown'">
            <MarkdownViewer v-if="detail.markdown_content.trim()" :content="detail.markdown_content" />
            <el-empty v-else description="本实验暂未填写 Markdown 正文" />
          </div>
          <div v-if="detail.has_pdf && tab === 'pdf'">
            <PdfViewer :pdf-url="`/api/experiments/${detail.id}/pdf`" />
          </div>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.crumb {
  margin-bottom: 12px;
}

.detail-hero {
  padding: 24px 26px;
  margin-bottom: 16px;
}

.hero-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.hero-badges {
  display: flex;
  align-items: center;
  gap: 8px;
}

.hero-deadline {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 13px;
  color: var(--ink-muted);
}

.detail-title {
  margin: 14px 0 6px;
  font-size: 26px;
  font-weight: 750;
  letter-spacing: -0.02em;
  color: var(--ink-primary);
}

.detail-desc {
  margin: 0 0 18px;
  font-size: 14.5px;
  color: var(--ink-secondary);
}

.hero-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  margin: 16px 0 8px;
}

.score-bar {
  display: flex;
  align-items: center;
  gap: 16px;
  flex-wrap: wrap;
  padding-top: 16px;
  border-top: 1px solid var(--el-border-color-lighter);
}

.score-item {
  display: inline-flex;
  align-items: baseline;
  gap: 8px;
  padding: 6px 12px;
  border-radius: 8px;
  background: var(--surface-subtle);
}

.score-k {
  font-size: 12px;
  color: var(--ink-muted);
}

.score-v {
  font-size: 15px;
  font-weight: 700;
  color: var(--ink-primary);
}

.attachment-bar {
  padding: 14px 18px;
  margin-bottom: 18px;
}

.attachment-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  flex-wrap: wrap;
}

.attachment-info {
  display: flex;
  align-items: center;
  gap: 12px;
}

.attachment-icon {
  width: 38px;
  height: 38px;
  border-radius: 10px;
  background: #ecfdf5;
  color: #047857;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: 18px;
}

.attachment-label {
  font-size: 12px;
  color: var(--ink-muted);
}

.attachment-name {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--ink-primary);
}

.dl-progress {
  margin-top: 12px;
}

.reader-card {
  overflow: hidden;
}

.reader-head {
  padding: 12px 20px;
  background: var(--surface-subtle);
  border-bottom: 1px solid var(--line-subtle);
}

.tab-switch {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.tab-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 7px 14px;
  border: 1px solid transparent;
  border-radius: 8px;
  background: transparent;
  color: var(--ink-secondary);
  font-size: 13.5px;
  font-weight: 600;
  cursor: pointer;
  transition: all 0.16s ease;
}

.tab-btn:hover {
  background: rgba(99, 38, 120, 0.06);
  color: var(--nju-purple);
}

.tab-btn.active {
  background: #ffffff;
  color: var(--nju-purple);
  border-color: var(--nju-purple-border);
  box-shadow: var(--shadow-xs);
}

.pdf-name {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--ink-faint);
  max-width: 180px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.reader-body {
  padding: 24px 28px 32px;
}

@media (max-width: 768px) {
  .detail-hero {
    padding: 18px;
  }
  .reader-body {
    padding: 16px;
  }
}
</style>
