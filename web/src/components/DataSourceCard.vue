<script setup lang="ts">
import { computed } from 'vue'
import { ElMessage } from 'element-plus'
import { copyText } from '@/utils/clipboard'
import type { DataSourceStatus } from '@/api/types'

const props = defineProps<{ status: DataSourceStatus | null }>()

const items = computed(() => {
  if (!props.status) return []
  return [
    { key: 'hive', label: 'Hive', item: props.status.hive },
    { key: 'kafka', label: 'Kafka', item: props.status.kafka },
  ]
})

async function copyKafkaId() {
  const value = props.status?.kafka_group_id
  if (!value) return
  if (await copyText(value)) {
    ElMessage.success('已复制 Kafka 消费组')
  } else {
    ElMessage.error('复制失败，请手动选择')
  }
}
</script>

<template>
  <el-card shadow="never" class="ds-card">
    <template #header>数据源状态</template>
    <div v-if="!status" class="muted">加载中…</div>
    <template v-else>
      <div v-for="row in items" :key="row.key" class="row">
        <span class="name">{{ row.label }}</span>
        <el-tag :type="row.item.online ? 'success' : 'danger'" size="small">
          {{ row.item.online ? '在线' : '离线' }}
        </el-tag>
        <span class="muted">{{ row.item.addr }}</span>
        <span class="muted">{{ row.item.latency_ms }} ms</span>
        <span v-if="!row.item.online && row.item.error" class="error">{{ row.item.error }}</span>
      </div>
      <el-divider />
      <div class="row">
        <span class="name">Kafka 消费组</span>
        <template v-if="status.kafka_group_id">
          <code>{{ status.kafka_group_id }}</code>
          <el-button size="small" text type="primary" @click="copyKafkaId">复制</el-button>
        </template>
        <span v-else class="muted">加入小组后生成</span>
      </div>
    </template>
  </el-card>
</template>

<style scoped>
.ds-card {
  margin-bottom: 16px;
}
.row {
  display: flex;
  align-items: center;
  gap: 10px;
  margin: 6px 0;
  flex-wrap: wrap;
}
.name {
  width: 90px;
  color: var(--el-text-color-secondary);
}
.muted {
  color: var(--el-text-color-secondary);
  font-size: 13px;
}
.error {
  color: var(--el-color-danger);
  font-size: 12px;
  word-break: break-all;
}
</style>
