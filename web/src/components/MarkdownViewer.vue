<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import DOMPurify from 'dompurify'
import { marked } from 'marked'
import { codeToHtml } from 'shiki'
import { copyText } from '@/utils/clipboard'

const props = defineProps<{ content: string }>()
const container = ref<HTMLElement | null>(null)
let renderSeq = 0

function escapeHtml(text: string) {
  return text.replace(/[&<>"']/g, (ch) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[ch] || ch)
}

async function render() {
  const seq = ++renderSeq
  const target = container.value
  if (!target) return
  const html = marked.parse(props.content || '', { async: false }) as string
  target.innerHTML = DOMPurify.sanitize(html)

  const codes = Array.from(target.querySelectorAll('pre > code'))
  for (const code of codes) {
    const text = code.textContent || ''
    const language = Array.from(code.classList)
      .find((name) => name.startsWith('language-'))
      ?.slice('language-'.length) || 'text'
    let highlighted: string
    try {
      highlighted = await codeToHtml(text, { lang: language, theme: 'github-light' })
    } catch {
      highlighted = `<pre><code>${escapeHtml(text)}</code></pre>`
    }
    if (seq !== renderSeq) return
    const wrapper = document.createElement('div')
    wrapper.className = 'code-block'
    wrapper.dataset.raw = text
    const button = document.createElement('button')
    button.type = 'button'
    button.dataset.copyBtn = '1'
    button.textContent = '复制'
    const body = document.createElement('div')
    body.innerHTML = DOMPurify.sanitize(highlighted)
    wrapper.append(button, body)
    code.parentElement?.replaceWith(wrapper)
  }
}

async function onClick(event: MouseEvent) {
  const target = (event.target as HTMLElement).closest('[data-copy-btn]')
  if (!target) return
  const wrapper = target.closest('.code-block') as HTMLElement | null
  const code = wrapper?.querySelector('code')
  const text = code?.textContent || wrapper?.dataset.raw || ''
  if (await copyText(text)) {
    ElMessage.success('代码已复制')
  } else {
    ElMessage.error('复制失败，请手动选择')
  }
}

watch(
  () => props.content,
  async () => {
    await nextTick()
    await render()
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  renderSeq++
})
</script>

<template>
  <div ref="container" class="markdown" @click="onClick" />
</template>

<style scoped>
.markdown :deep(img) {
  max-width: 100%;
}
.markdown :deep(pre) {
  margin: 0;
  overflow: auto;
}
.markdown :deep(.code-block) {
  position: relative;
  margin: 12px 0;
}
.markdown :deep(.code-block > button) {
  position: absolute;
  top: 6px;
  right: 8px;
  z-index: 1;
  font-size: 12px;
  padding: 2px 8px;
  cursor: pointer;
  border: 1px solid var(--el-border-color);
  border-radius: 4px;
  background: var(--el-bg-color);
}
.markdown :deep(.code-block > div) {
  border-radius: 6px;
  overflow: hidden;
}
</style>
