<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { listExperiments } from '@/api/experiment'
import { errorMessage } from '@/api/http'
import { useAuthStore } from '@/stores/auth'
import type { ExperimentSummary } from '@/api/types'

const auth = useAuthStore()
const router = useRouter()
const items = ref<ExperimentSummary[]>([])
const loading = ref(false)
const includeArchived = ref(false)

const grouped = computed(() => {
  const map = new Map<string, ExperimentSummary[]>()
  for (const item of items.value) {
    const list = map.get(item.category) || []
    list.push(item)
    map.set(item.category, list)
  }
  return Array.from(map.entries())
})

function formatTime(value: string | null) {
  if (!value) return '未设置'
  return new Date(value).toLocaleString()
}

async function load() {
  loading.value = true
  try {
    items.value = await listExperiments({ include_archived: auth.isStaff && includeArchived.value })
  } catch (error) {
    ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <div v-loading="loading">
    <div class="toolbar">
      <h2>实验列表</h2>
      <div class="right">
        <el-checkbox v-if="auth.isStaff" v-model="includeArchived" @change="load">显示归档</el-checkbox>
        <el-button v-if="auth.isAdmin" type="primary" @click="router.push('/admin/experiments')">实验管理</el-button>
      </div>
    </div>

    <el-empty v-if="!loading && items.length === 0" description="暂无实验" />
    <section v-for="[category, list] in grouped" :key="category" class="category">
      <h3>{{ category }}</h3>
      <div class="grid">
        <el-card v-for="item in list" :key="item.id" shadow="hover" class="card" @click="router.push(`/experiments/${item.id}`)">
          <div class="card-head">
            <span class="title">{{ item.title }}</span>
            <el-tag v-if="item.archived" type="info" size="small">归档</el-tag>
          </div>
          <p class="desc">{{ item.description || '暂无描述' }}</p>
          <div class="meta">
            <el-tag size="small">{{ item.eval_mode }}</el-tag>
            <span>自动 {{ item.auto_max_score }} + 人工 {{ item.manual_max_score }}</span>
            <span v-if="item.score_cap">封顶 {{ item.score_cap }}</span>
          </div>
          <div class="deadline">截止：{{ formatTime(item.deadline) }}</div>
        </el-card>
      </div>
    </section>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.right {
  display: flex;
  align-items: center;
  gap: 12px;
}
.category {
  margin-bottom: 24px;
}
.grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(280px, 1fr));
  gap: 16px;
}
.card {
  cursor: pointer;
}
.card-head {
  display: flex;
  align-items: center;
  gap: 8px;
}
.title {
  font-weight: 600;
  font-size: 16px;
}
.desc {
  color: var(--el-text-color-secondary);
  min-height: 40px;
  margin: 8px 0;
  overflow: hidden;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
}
.meta {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 13px;
  color: var(--el-text-color-regular);
}
.deadline {
  margin-top: 8px;
  font-size: 12px;
  color: var(--el-text-color-secondary);
}
</style>
