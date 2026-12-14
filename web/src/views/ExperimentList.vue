<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { ArrowRight, Clock, Document, FolderOpened, Setting } from '@element-plus/icons-vue'
import { listExperiments } from '@/api/experiment'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { useAuthStore } from '@/stores/auth'
import type { ExperimentSummary } from '@/api/types'

const auth = useAuthStore()
const router = useRouter()
const items = ref<ExperimentSummary[]>([])
const loading = ref(false)
const includeArchived = ref(false)
const selectedCategory = ref('ALL')

const categories = computed(() => {
  const set = new Set<string>()
  for (const item of items.value) set.add(item.category)
  return Array.from(set)
})

const filtered = computed(() => {
  if (selectedCategory.value === 'ALL') return items.value
  return items.value.filter((item) => item.category === selectedCategory.value)
})

const grouped = computed(() => {
  const map = new Map<string, ExperimentSummary[]>()
  for (const item of filtered.value) {
    const list = map.get(item.category) || []
    list.push(item)
    map.set(item.category, list)
  }
  return Array.from(map.entries())
})

function formatTime(value: string | null) {
  if (!value) return '未设置截止时间'
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}

function isPastDeadline(value: string | null) {
  if (!value) return false
  return new Date(value).getTime() < Date.now()
}

function modeLabel(mode: ExperimentSummary['eval_mode']) {
  switch (mode) {
    case 'ONLINE':
      return '在线评测'
    case 'OFFLINE':
      return '离线评测'
    default:
      return '在线 / 离线'
  }
}

async function load() {
  loading.value = true
  try {
    items.value = await listExperiments({ include_archived: auth.isStaff && includeArchived.value })
    if (selectedCategory.value !== 'ALL' && !categories.value.includes(selectedCategory.value)) {
      selectedCategory.value = 'ALL'
    }
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <div v-loading="loading">
    <div class="page-header">
      <div>
        <h1 class="page-title">实验大厅</h1>
        <p class="page-subtitle">浏览课程各阶段实验指导书、PDF 文档、附件资源与截止时间</p>
      </div>
      <div class="page-actions">
        <el-checkbox v-if="auth.isStaff" v-model="includeArchived" border @change="load">
          显示已归档实验
        </el-checkbox>
        <el-button v-if="auth.isAdmin" type="primary" @click="router.push('/admin/experiments')">
          <el-icon><Setting /></el-icon>
          <span>管理实验</span>
        </el-button>
      </div>
    </div>

    <div v-if="categories.length > 1" class="filter-pills">
      <button
        type="button"
        class="pill"
        :class="{ active: selectedCategory === 'ALL' }"
        @click="selectedCategory = 'ALL'"
      >
        全部阶段 <span class="pill-count tabular">{{ items.length }}</span>
      </button>
      <button
        v-for="cat in categories"
        :key="cat"
        type="button"
        class="pill"
        :class="{ active: selectedCategory === cat }"
        @click="selectedCategory = cat"
      >
        {{ cat }}
        <span class="pill-count tabular">{{ items.filter((i) => i.category === cat).length }}</span>
      </button>
    </div>

    <div v-if="!loading && grouped.length === 0" class="empty-wrap surface-card">
      <el-empty description="当前暂无已发布的实验内容" />
    </div>

    <section v-for="[category, list] in grouped" :key="category" class="category-section">
      <div class="category-head">
        <h2 class="category-title">{{ category }}</h2>
        <span class="category-count tabular">{{ list.length }} 个实验</span>
      </div>

      <div class="exp-grid">
        <article
          v-for="item in list"
          :key="item.id"
          class="exp-card surface-card"
          :class="{ archived: item.archived }"
          @click="router.push(`/experiments/${item.id}`)"
        >
          <div class="exp-top">
            <div class="exp-badges">
              <span class="mode-badge" :class="`mode-${item.eval_mode.toLowerCase()}`">
                {{ modeLabel(item.eval_mode) }}
              </span>
              <el-tag v-if="item.archived" type="info" size="small" effect="plain">已归档</el-tag>
            </div>
            <el-icon class="exp-arrow"><ArrowRight /></el-icon>
          </div>

          <div v-if="auth.isStaff" class="exp-staff-actions">
            <el-button
              size="small"
              type="primary"
              plain
              @click.stop="router.push(`/admin/experiments/${item.id}/submissions`)"
            >
              批阅与成绩
            </el-button>
          </div>

          <h3 class="exp-title">{{ item.title }}</h3>
          <p class="exp-desc">{{ item.description || '点击查看实验说明、文档与数据源参数。' }}</p>

          <div class="exp-scores tabular">
            <span>自动 <strong>{{ item.auto_max_score }}</strong> 分</span>
            <span class="sep">·</span>
            <span>人工 <strong>{{ item.manual_max_score }}</strong> 分</span>
            <template v-if="item.score_cap">
              <span class="sep">·</span>
              <span>封顶 <strong>{{ item.score_cap }}</strong></span>
            </template>
          </div>

          <div class="exp-foot">
            <div class="exp-deadline" :class="{ overdue: isPastDeadline(item.deadline) }">
              <el-icon><Clock /></el-icon>
              <span class="tabular">{{ formatTime(item.deadline) }}</span>
            </div>
            <div class="exp-assets">
              <span v-if="item.has_pdf" class="asset-chip" title="含 PDF 文档">
                <el-icon><Document /></el-icon>PDF
              </span>
              <span v-if="item.has_attachment" class="asset-chip asset-zip" title="含实验附件">
                <el-icon><FolderOpened /></el-icon>附件
              </span>
            </div>
          </div>
        </article>
      </div>
    </section>
  </div>
</template>

<style scoped>
.filter-pills {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 22px;
}

.pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 14px;
  border-radius: 999px;
  border: 1px solid var(--line-subtle);
  background: var(--surface-card);
  color: var(--ink-secondary);
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
  transition: all 0.16s ease;
}

.pill:hover {
  border-color: var(--nju-purple-border);
  color: var(--nju-purple);
}

.pill.active {
  background: var(--nju-purple);
  border-color: var(--nju-purple);
  color: #ffffff;
}

.pill-count {
  font-size: 11.5px;
  opacity: 0.78;
}

.empty-wrap {
  padding: 40px 20px;
}

.category-section {
  margin-bottom: 28px;
}

.category-head {
  display: flex;
  align-items: baseline;
  gap: 10px;
  margin-bottom: 14px;
}

.category-title {
  margin: 0;
  font-size: 16px;
  font-weight: 700;
  color: var(--ink-primary);
}

.category-count {
  font-size: 12.5px;
  color: var(--ink-faint);
}

.exp-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(310px, 1fr));
  gap: 16px;
}

.exp-card {
  display: flex;
  flex-direction: column;
  padding: 20px;
  cursor: pointer;
  transition: transform 0.18s ease, border-color 0.18s ease, box-shadow 0.18s ease;
}

.exp-card:hover {
  transform: translateY(-2px);
  border-color: var(--nju-purple-border);
  box-shadow: var(--shadow-sm);
}

.exp-card:hover .exp-arrow {
  transform: translateX(3px);
  color: var(--nju-purple);
}

.exp-card.archived {
  opacity: 0.78;
  background: var(--surface-subtle);
}

.exp-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 12px;
}

.exp-badges {
  display: flex;
  align-items: center;
  gap: 8px;
}

.mode-badge {
  font-size: 11.5px;
  font-weight: 600;
  padding: 2px 9px;
  border-radius: 999px;
}

.mode-both {
  background: var(--nju-purple-soft);
  color: var(--nju-purple);
}

.mode-online {
  background: #ecfdf5;
  color: #047857;
}

.mode-offline {
  background: #eff6ff;
  color: #1d4ed8;
}

.exp-arrow {
  color: var(--ink-faint);
  transition: transform 0.16s ease, color 0.16s ease;
}

.exp-staff-actions {
  margin: 6px 0 2px;
}

.exp-title {
  margin: 0 0 8px;
  font-size: 17px;
  font-weight: 700;
  color: var(--ink-primary);
  line-height: 1.35;
}

.exp-desc {
  margin: 0 0 16px;
  font-size: 13.5px;
  color: var(--ink-muted);
  min-height: 42px;
  overflow: hidden;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
}

.exp-scores {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  font-size: 12.5px;
  color: var(--ink-secondary);
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--surface-subtle);
  margin-bottom: 14px;
}

.exp-scores strong {
  color: var(--ink-primary);
}

.sep {
  color: var(--ink-faint);
}

.exp-foot {
  margin-top: auto;
  padding-top: 12px;
  border-top: 1px solid var(--el-border-color-lighter);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.exp-deadline {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 12px;
  color: var(--ink-muted);
}

.exp-deadline.overdue {
  color: #b91c1c;
}

.exp-assets {
  display: flex;
  align-items: center;
  gap: 6px;
}

.asset-chip {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 2px 7px;
  border-radius: 6px;
  font-size: 11.5px;
  font-weight: 600;
  background: #f1f5f9;
  color: #334155;
}

.asset-zip {
  background: #ecfdf5;
  color: #047857;
}
</style>
