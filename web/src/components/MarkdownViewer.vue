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
    const language =
      Array.from(code.classList)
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

    const header = document.createElement('div')
    header.className = 'code-header'

    const langBadge = document.createElement('span')
    langBadge.className = 'code-lang'
    langBadge.textContent = language

    const button = document.createElement('button')
    button.type = 'button'
    button.className = 'copy-btn'
    button.dataset.copyBtn = '1'
    button.textContent = '复制代码'

    header.append(langBadge, button)

    const body = document.createElement('div')
    body.className = 'code-body'
    body.innerHTML = DOMPurify.sanitize(highlighted)

    wrapper.append(header, body)
    code.parentElement?.replaceWith(wrapper)
  }
}

async function onClick(event: MouseEvent) {
  const button = (event.target as HTMLElement).closest('[data-copy-btn]') as HTMLButtonElement | null
  if (!button) return
  const wrapper = button.closest('.code-block') as HTMLElement | null
  const code = wrapper?.querySelector('code')
  const text = code?.textContent || wrapper?.dataset.raw || ''
  if (await copyText(text)) {
    const prev = button.textContent
    button.textContent = '已复制'
    button.dataset.copied = '1'
    window.setTimeout(() => {
      button.textContent = prev || '复制代码'
      delete button.dataset.copied
    }, 1600)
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
.markdown {
  color: #1e293b;
  font-size: 15px;
  line-height: 1.78;
  word-break: break-word;
}

.markdown :deep(h1),
.markdown :deep(h2),
.markdown :deep(h3),
.markdown :deep(h4) {
  color: var(--ink-primary);
  font-weight: 700;
  letter-spacing: -0.015em;
  line-height: 1.35;
  margin: 1.5em 0 0.65em;
}

.markdown :deep(h1) {
  font-size: 1.75em;
  padding-bottom: 0.35em;
  border-bottom: 1px solid var(--line-subtle);
  margin-top: 0.2em;
}

.markdown :deep(h2) {
  font-size: 1.38em;
  padding-bottom: 0.25em;
  border-bottom: 1px solid var(--el-border-color-lighter);
}

.markdown :deep(h3) {
  font-size: 1.15em;
}

.markdown :deep(p) {
  margin: 0.75em 0;
}

.markdown :deep(ul),
.markdown :deep(ol) {
  padding-left: 1.5em;
  margin: 0.7em 0;
}

.markdown :deep(li) {
  margin: 0.32em 0;
}

.markdown :deep(blockquote) {
  margin: 1em 0;
  padding: 10px 16px;
  border-left: 3.5px solid var(--nju-purple);
  background: var(--nju-purple-soft);
  border-radius: 0 8px 8px 0;
  color: var(--ink-secondary);
}

.markdown :deep(blockquote > p) {
  margin: 0.25em 0;
}

.markdown :deep(a) {
  color: var(--nju-purple);
  text-decoration: underline;
  text-underline-offset: 3px;
}

.markdown :deep(img) {
  max-width: 100%;
  border-radius: 8px;
  border: 1px solid var(--line-subtle);
}

.markdown :deep(:not(pre) > code) {
  padding: 2px 6px;
  border-radius: 5px;
  background: var(--surface-muted);
  color: var(--nju-purple-dark);
  font-size: 0.88em;
}

.markdown :deep(table) {
  width: 100%;
  border-collapse: collapse;
  margin: 1.1em 0;
  font-size: 14px;
  overflow: hidden;
  border-radius: 8px;
  border: 1px solid var(--line-subtle);
}

.markdown :deep(th),
.markdown :deep(td) {
  padding: 9px 12px;
  border: 1px solid var(--line-subtle);
  text-align: left;
}

.markdown :deep(th) {
  background: var(--surface-subtle);
  font-weight: 650;
}

.markdown :deep(.code-block) {
  margin: 16px 0;
  border-radius: 10px;
  border: 1px solid var(--line-subtle);
  overflow: hidden;
  background: #ffffff;
}

.markdown :deep(.code-header) {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 7px 12px;
  background: #f8fafc;
  border-bottom: 1px solid var(--line-subtle);
}

.markdown :deep(.code-lang) {
  font-family: var(--font-mono);
  font-size: 11.5px;
  font-weight: 600;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--ink-muted);
}

.markdown :deep(.copy-btn) {
  font-size: 12px;
  font-weight: 500;
  padding: 3px 10px;
  cursor: pointer;
  border: 1px solid var(--line-subtle);
  border-radius: 6px;
  background: #ffffff;
  color: var(--ink-secondary);
  transition: all 0.15s ease;
}

.markdown :deep(.copy-btn:hover) {
  border-color: var(--nju-purple-border);
  color: var(--nju-purple);
  background: var(--nju-purple-soft);
}

.markdown :deep(.copy-btn[data-copied='1']) {
  border-color: #a7f3d0;
  background: #ecfdf5;
  color: #047857;
}

.markdown :deep(.code-body pre) {
  margin: 0;
  padding: 14px 16px;
  overflow-x: auto;
  font-size: 13.5px;
  line-height: 1.65;
}
</style>
