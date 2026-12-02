export function passwordError(value: string): string | null {
  const runes = Array.from(value).length
  const bytes = new TextEncoder().encode(value).length
  if (runes < 8) return '密码至少 8 个字符'
  if (bytes > 72) return '密码不能超过 72 字节'
  return null
}
