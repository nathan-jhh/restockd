// 链接协议安全校验：防止上游返回 javascript: / data: 等畸形 URL 注入 <a href> 引发 Stored XSS

export function safeHttpUrl(raw?: string | null): string {
  const s = (raw ?? '').trim()
  if (!s) return ''
  try {
    const parsed = new URL(s)
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return s
    }
  } catch {
    // 忽略非法 URL
  }
  return ''
}

export function safeDeepLink(raw?: string | null): string {
  const s = (raw ?? '').trim()
  if (!s) return ''
  if (/^alipays:\/\//i.test(s)) {
    // 禁止控制字符
    return /[\u0000-\u001f\u007f]/.test(s) ? '' : s
  }
  return safeHttpUrl(s)
}
