/**
 * 从 Axios 错误或普通 Error 中提取可展示给用户的真实错误信息。
 */
export function apiErrorMessage(err: any, fallback: string): string {
  const data = err?.response?.data
  if (typeof data === 'string' && data.trim()) return data.trim()
  if (typeof data?.error === 'string' && data.error.trim()) return data.error.trim()
  if (typeof data?.message === 'string' && data.message.trim()) return data.message.trim()
  if (typeof err?.message === 'string' && err.message.trim()) return err.message.trim()
  return fallback
}
