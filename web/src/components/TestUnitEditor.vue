<script setup lang="ts">
import { computed } from 'vue'
import { ElMessage } from 'element-plus'
import { MagicStick } from '@element-plus/icons-vue'

const props = withDefaults(defineProps<{ modelValue: string; rows?: number }>(), { rows: 20 })
const emit = defineEmits<{ 'update:modelValue': [string] }>()

const text = computed({
  get: () => props.modelValue,
  set: (value) => emit('update:modelValue', value),
})

const parseError = computed(() => {
  if (!props.modelValue.trim()) return '规则 JSON 不能为空'
  try {
    const parsed = JSON.parse(props.modelValue)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return '规则 JSON 顶层必须是对象'
    return ''
  } catch (error) {
    return (error as Error).message
  }
})

const lineCount = computed(() => props.modelValue.split('\n').length)

function format() {
  if (parseError.value) {
    ElMessage.error('请先修正 JSON 格式错误')
    return
  }
  text.value = JSON.stringify(JSON.parse(props.modelValue), null, 2)
}
</script>

<template>
  <div class="editor">
    <div class="editor-head">
      <div class="editor-meta">
        <span class="mono">payload.json</span>
        <span class="muted">{{ lineCount }} 行</span>
      </div>
      <el-button size="small" plain @click="format">
        <el-icon><MagicStick /></el-icon>
        <span>格式化</span>
      </el-button>
    </div>
    <el-input v-model="text" type="textarea" :rows="rows" class="mono-input" spellcheck="false" />
    <div v-if="parseError" class="editor-error">
      <span class="error-title">格式错误</span>
      <span class="mono">{{ parseError }}</span>
    </div>
    <p class="editor-hint">
      支持 <code>eq</code> / <code>range</code> / <code>not_empty</code> / <code>set_equals</code> 四种断言；
      双模实验的在线与离线 <code>check_id</code> 及单题分值必须一一相等；规则总分必须等于实验的自动评测满分。
    </p>
  </div>
</template>

<style scoped>
.editor {
  width: 100%;
}

.editor-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
}

.editor-meta {
  display: flex;
  align-items: center;
  gap: 10px;
  font-size: 12.5px;
  color: var(--ink-secondary);
}

.muted {
  color: var(--ink-muted);
}

.mono {
  font-family: var(--font-mono);
}

.mono-input :deep(textarea) {
  font-family: var(--font-mono);
  font-size: 12.5px;
  line-height: 1.6;
}

.editor-error {
  display: flex;
  gap: 8px;
  margin-top: 8px;
  font-size: 12.5px;
  color: #b91c1c;
}

.error-title {
  font-weight: 600;
}

.editor-hint {
  margin: 10px 0 0;
  font-size: 12px;
  line-height: 1.7;
  color: var(--ink-muted);
}

.editor-hint code {
  padding: 1px 4px;
  border-radius: 4px;
  background: var(--surface-muted);
  font-family: var(--font-mono);
}
</style>
