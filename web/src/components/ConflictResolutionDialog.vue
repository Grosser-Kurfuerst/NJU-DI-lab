<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { ConflictChoice } from '@/utils/review'
import { conflictChoices } from '@/utils/review'
import type { OwnershipConflict } from '@/api/types'

const props = defineProps<{
  modelValue: boolean
  conflicts: OwnershipConflict[]
  /** 本次批阅/切版的目标小组。 */
  targetGroupId: number
  targetGroupNo: number
  submitting?: boolean
}>()
const emit = defineEmits<{
  'update:modelValue': [boolean]
  confirm: [ConflictChoice[]]
}>()

const visible = computed({
  get: () => props.modelValue,
  set: (value) => emit('update:modelValue', value),
})

const choices = ref<ConflictChoice[]>([])

watch(
  () => [props.modelValue, props.conflicts] as const,
  ([open]) => {
    if (open) choices.value = conflictChoices(props.conflicts)
  },
  { immediate: true, deep: true },
)
</script>

<template>
  <el-dialog v-model="visible" title="裁定成绩归属" width="640px">
    <el-alert
      type="warning"
      :closable="false"
      title="以下学生已在其他小组存在已批阅成绩，请为每人指定唯一归属小组后再提交"
      class="conflict-tip"
    />
    <el-table :data="choices" size="small">
      <el-table-column label="学生" min-width="150">
        <template #default="{ row }">
          <div class="student-name">{{ row.real_name }}</div>
          <div class="student-id mono">{{ row.student_id }}</div>
        </template>
      </el-table-column>
      <el-table-column label="归属小组" min-width="260">
        <template #default="{ row }">
          <el-radio-group v-model="row.owner_group_id">
            <el-radio :value="row.previous_group_id">
              保留原组（第 {{ row.previous_group_no }} 组）
            </el-radio>
            <el-radio :value="targetGroupId">移交本组（第 {{ targetGroupNo }} 组）</el-radio>
          </el-radio-group>
        </template>
      </el-table-column>
    </el-table>
    <template #footer>
      <el-button @click="visible = false">取消</el-button>
      <el-button type="primary" :loading="submitting" @click="emit('confirm', choices)">
        确认裁定并提交
      </el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.conflict-tip {
  margin-bottom: 10px;
}

.student-name {
  font-weight: 600;
  color: var(--ink-primary);
}

.student-id {
  font-size: 12px;
  color: var(--ink-muted);
}
</style>
