<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { Delete, Plus } from '@element-plus/icons-vue'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { updateEnvPorts } from '@/api/env'
import type { MyEnvView, PortMapping } from '@/api/types'

const props = defineProps<{ view: MyEnvView; disabled?: boolean }>()
const emit = defineEmits<{ saved: [view: MyEnvView] }>()

const draft = ref<PortMapping[]>([])
const saving = ref(false)

const basePort = computed(() => props.view.locked_ports?.[0]?.host_port ?? 0)
const locked = computed(() => props.view.locked_ports ?? [])
const editable = computed(
  () => !props.disabled && (props.view.status === 'RUNNING' || props.view.status === 'STOPPED'),
)
const allPorts = computed(() => {
  const ports: number[] = []
  for (let p = basePort.value + 3; p <= basePort.value + 19; p += 1) ports.push(p)
  return ports
})
const usedPorts = computed(() => new Set(draft.value.map((m) => m.host_port)))
const canAdd = computed(() => draft.value.length < 17 && allPorts.value.some((p) => !usedPorts.value.has(p)))

watch(
  () => props.view,
  (view) => {
    draft.value = (view.custom_ports ?? []).map((m) => ({ ...m }))
  },
  { immediate: true, deep: true },
)

function portsFor(row: PortMapping) {
  return allPorts.value.filter((p) => p === row.host_port || !usedPorts.value.has(p))
}

function addRow() {
  const free = allPorts.value.find((p) => !usedPorts.value.has(p))
  if (free === undefined) return
  draft.value.push({ host_port: free, container_port: 8020, remark: '' })
}

function removeRow(index: number) {
  draft.value.splice(index, 1)
}

async function save() {
  if (!editable.value) return
  for (const row of draft.value) {
    if (!row.container_port || row.container_port < 1 || row.container_port > 65535) {
      ElMessage.error('容器端口必须在 1..65535 之间')
      return
    }
    if (row.remark.length > 64) {
      ElMessage.error('端口备注不能超过 64 个字符')
      return
    }
  }
  saving.value = true
  try {
    const updated = await updateEnvPorts(props.view.port_config_version ?? 0, draft.value)
    ElMessage.success('端口映射已更新并完成热发布')
    emit('saved', updated)
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div class="port-mapping">
    <el-alert type="info" :closable="false" show-icon>
      <template #title>请在容器内监听 0.0.0.0（不要只监听 127.0.0.1）；HDFS 客户端建议映射 8020 端口。</template>
    </el-alert>

    <div class="section-head">
      <div>
        <h3>固定入口</h3>
        <p>以下 3 个端口由平台保留，不可修改。</p>
      </div>
    </div>
    <el-table :data="locked" size="small" class="locked-table">
      <el-table-column prop="host_port" label="宿主机端口" width="130" />
      <el-table-column prop="container_port" label="容器端口" width="130" />
      <el-table-column prop="remark" label="用途" />
      <el-table-column label="状态" width="100">
        <template #default><el-tag size="small" type="info">锁定</el-tag></template>
      </el-table-column>
    </el-table>

    <div class="section-head">
      <div>
        <h3>自定义映射</h3>
        <p>
          可用宿主机端口 {{ basePort + 3 }}–{{ basePort + 19 }}，最多 17 条；端口版本 v{{
            view.port_config_version
          }}。
        </p>
      </div>
      <el-button v-if="editable" size="small" :icon="Plus" :disabled="!canAdd" @click="addRow">
        添加映射
      </el-button>
    </div>

    <el-table v-if="draft.length" :data="draft" size="small">
      <el-table-column label="宿主机端口" width="170">
        <template #default="{ row }">
          <el-select v-model="row.host_port" :disabled="!editable" size="small">
            <el-option v-for="p in portsFor(row)" :key="p" :label="String(p)" :value="p" />
          </el-select>
        </template>
      </el-table-column>
      <el-table-column label="容器端口" width="150">
        <template #default="{ row }">
          <el-input-number
            v-model="row.container_port"
            :min="1"
            :max="65535"
            :disabled="!editable"
            controls-position="right"
            size="small"
          />
        </template>
      </el-table-column>
      <el-table-column label="备注">
        <template #default="{ row }">
          <el-input v-model="row.remark" :disabled="!editable" maxlength="64" size="small" />
        </template>
      </el-table-column>
      <el-table-column v-if="editable" label="操作" width="80">
        <template #default="{ $index }">
          <el-button link type="danger" :icon="Delete" @click="removeRow($index)">删除</el-button>
        </template>
      </el-table-column>
    </el-table>
    <el-empty v-else :description="editable ? '尚未配置自定义端口' : '当前状态不可修改端口'" :image-size="64" />

    <div v-if="editable" class="actions">
      <el-button type="primary" :loading="saving" @click="save">保存并热发布</el-button>
    </div>
  </div>
</template>

<style scoped>
.port-mapping {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.section-head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 16px;
}
.section-head h3 {
  margin: 0;
  font-size: 15px;
}
.section-head p {
  margin: 4px 0 0;
  color: var(--text-muted);
  font-size: 12px;
}
.actions {
  display: flex;
  justify-content: flex-end;
}
</style>
