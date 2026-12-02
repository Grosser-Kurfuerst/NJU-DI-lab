<script setup lang="ts">
import { computed, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { Check, CopyDocument } from '@element-plus/icons-vue'
import { copyText } from '@/utils/clipboard'
import type { DataSourceStatus } from '@/api/types'

const props = defineProps<{ status: DataSourceStatus | null }>()
const copied = ref(false)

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
    copied.value = true
    ElMessage.success('已复制 Kafka 消费组')
    window.setTimeout(() => (copied.value = false), 1800)
  } else {
    ElMessage.error('复制失败，请手动选择')
  }
}
</script>

<template>
  <section class="ds-panel surface-card">
    <div v-if="!status" class="ds-loading">正在获取内网数据源探活状态…</div>
    <div v-else class="ds-grid">
      <div class="ds-nodes">
        <div v-for="row in items" :key="row.key" class="node-pill">
          <span class="dot" :class="row.item.online ? 'online' : 'offline'" />
          <div class="node-body">
            <div class="node-head">
              <span class="node-label">{{ row.label }}</span>
              <span class="node-state" :class="row.item.online ? 'online' : 'offline'">
                {{ row.item.online ? '在线' : '离线' }}
              </span>
              <span class="node-latency mono tabular">{{ row.item.latency_ms }} ms</span>
            </div>
            <div class="node-addr mono">{{ row.item.addr }}</div>
            <div v-if="!row.item.online && row.item.error" class="node-error" :title="row.item.error">
              {{ row.item.error }}
            </div>
          </div>
        </div>
      </div>

      <div class="kafka-box">
        <div class="kafka-label">本组 Kafka 消费组 ID</div>
        <div v-if="status.kafka_group_id" class="kafka-value-row">
          <code class="kafka-code">{{ status.kafka_group_id }}</code>
          <el-button size="small" :type="copied ? 'success' : 'primary'" plain @click="copyKafkaId">
            <el-icon><component :is="copied ? Check : CopyDocument" /></el-icon>
            <span>{{ copied ? '已复制' : '复制' }}</span>
          </el-button>
        </div>
        <div v-else class="kafka-empty">加入实验小组后自动分配</div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.ds-panel {
  padding: 14px 18px;
  margin-bottom: 18px;
}

.ds-loading {
  font-size: 13px;
  color: var(--ink-muted);
}

.ds-grid {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  flex-wrap: wrap;
}

.ds-nodes {
  display: flex;
  align-items: stretch;
  gap: 12px;
  flex-wrap: wrap;
  flex: 1;
}

.node-pill {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 10px 14px;
  border-radius: 10px;
  background: var(--surface-subtle);
  border: 1px solid var(--line-subtle);
  min-width: 230px;
  flex: 1;
}

.dot {
  width: 9px;
  height: 9px;
  border-radius: 999px;
  margin-top: 6px;
  flex-shrink: 0;
}

.dot.online {
  background: #10b981;
  box-shadow: 0 0 0 3px rgba(16, 185, 129, 0.18);
}

.dot.offline {
  background: #ef4444;
  box-shadow: 0 0 0 3px rgba(239, 68, 68, 0.16);
}

.node-body {
  min-width: 0;
  flex: 1;
}

.node-head {
  display: flex;
  align-items: center;
  gap: 8px;
}

.node-label {
  font-weight: 650;
  font-size: 13.5px;
  color: var(--ink-primary);
}

.node-state {
  font-size: 11.5px;
  font-weight: 600;
  padding: 0 6px;
  border-radius: 999px;
}

.node-state.online {
  background: #ecfdf5;
  color: #047857;
}

.node-state.offline {
  background: #fef2f2;
  color: #b91c1c;
}

.node-latency {
  margin-left: auto;
  font-size: 11.5px;
  color: var(--ink-faint);
}

.node-addr {
  margin-top: 2px;
  font-size: 12px;
  color: var(--ink-secondary);
}

.node-error {
  margin-top: 4px;
  font-size: 11.5px;
  color: #b91c1c;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  max-width: 280px;
}

.kafka-box {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px 14px;
  border-radius: 10px;
  background: var(--nju-purple-soft);
  border: 1px solid var(--nju-purple-border);
  min-width: 240px;
}

.kafka-label {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--nju-purple);
}

.kafka-value-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.kafka-code {
  font-size: 13.5px;
  font-weight: 650;
  color: var(--ink-primary);
}

.kafka-empty {
  font-size: 12.5px;
  color: var(--ink-muted);
}
</style>
