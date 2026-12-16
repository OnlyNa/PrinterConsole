import type { AIMode, AttentionCategory, PrintJobStatus } from '../types'

export type SemanticTone = 'blue' | 'green' | 'amber' | 'red' | 'gray'
export type NaiveTagType = 'default' | 'primary' | 'info' | 'success' | 'warning' | 'error'

export interface StatusMeta {
  label: string
  tone: SemanticTone
  tagType: NaiveTagType
  color: string
}

const TONE_TO_TAG: Record<SemanticTone, NaiveTagType> = {
  blue: 'info',
  green: 'success',
  amber: 'warning',
  red: 'error',
  gray: 'default',
}

const TONE_TO_COLOR: Record<SemanticTone, string> = {
  blue: 'var(--pc-blue)',
  green: 'var(--pc-green)',
  amber: 'var(--pc-amber)',
  red: 'var(--pc-red)',
  gray: 'var(--pc-muted)',
}

const DEVICE_STATUS_MAP: Record<string, { label: string; tone: SemanticTone }> = {
  STREAMING: { label: '实时画面', tone: 'green' },
  VNC_READY: { label: '画面服务就绪', tone: 'green' },
  ONLINE: { label: '在线待连', tone: 'blue' },
  CONNECTING: { label: 'SSH 连接中', tone: 'amber' },
  SSH_CONNECTED: { label: 'SSH 已连', tone: 'blue' },
  VNC_STARTING: { label: '启动 VNC', tone: 'amber' },
  VNC_INSTALLING: { label: '正在安装 VNC', tone: 'amber' },
  RECONNECTING: { label: '重连中', tone: 'amber' },
  VNC_NOT_INSTALLED: { label: '未安装 x11vnc', tone: 'amber' },
  HOST_KEY_UNTRUSTED: { label: '待确认指纹', tone: 'amber' },
  HOST_KEY_MISMATCH: { label: '指纹变更警告', tone: 'red' },
  AUTH_FAILED: { label: '认证失败', tone: 'red' },
  IDENTITY_CONFLICT: { label: '身份冲突', tone: 'red' },
  PORT_CONFLICT: { label: '端口冲突', tone: 'red' },
  OFFLINE: { label: '设备离线', tone: 'gray' },
  ERROR: { label: '连接异常', tone: 'red' },
  UNKNOWN: { label: '未连接', tone: 'gray' },
}

export function getDeviceStatusMeta(summaryStatus: string): StatusMeta {
  const entry = DEVICE_STATUS_MAP[summaryStatus] || { label: summaryStatus || '未知', tone: 'gray' as SemanticTone }
  return {
    label: entry.label,
    tone: entry.tone,
    tagType: TONE_TO_TAG[entry.tone],
    color: TONE_TO_COLOR[entry.tone],
  }
}

const AI_MODE_MAP: Record<AIMode, { label: string; tone: SemanticTone }> = {
  DISABLED: { label: '已禁用', tone: 'red' },
  READ_ONLY: { label: '只读', tone: 'blue' },
  INTERACTIVE: { label: '可交互', tone: 'amber' },
}

export function getAiModeMeta(aiMode: AIMode | string): StatusMeta {
  const entry = AI_MODE_MAP[aiMode as AIMode] || { label: aiMode || '只读', tone: 'gray' as SemanticTone }
  return {
    label: entry.label,
    tone: entry.tone,
    tagType: TONE_TO_TAG[entry.tone],
    color: TONE_TO_COLOR[entry.tone],
  }
}

const ATTENTION_CATEGORY_MAP: Record<AttentionCategory, { label: string; tone: SemanticTone }> = {
  all: { label: '全部待处理', tone: 'amber' },
  security: { label: '安全告警', tone: 'red' },
  auth_failed: { label: '认证失败', tone: 'red' },
  untrusted: { label: '待确认指纹', tone: 'amber' },
  vnc_missing: { label: '未安装 VNC', tone: 'amber' },
  other: { label: '其他异常', tone: 'amber' },
}

export function getAttentionCategoryMeta(cat: AttentionCategory): StatusMeta {
  const entry = ATTENTION_CATEGORY_MAP[cat] || { label: cat, tone: 'amber' as SemanticTone }
  return {
    label: entry.label,
    tone: entry.tone,
    tagType: TONE_TO_TAG[entry.tone],
    color: TONE_TO_COLOR[entry.tone],
  }
}

export function formatPrintJobSummary(job?: PrintJobStatus): { label: string; tone: SemanticTone; progressPct: number | null } {
  if (!job || !job.available) {
    return { label: '任务状态未知', tone: 'gray', progressPct: null }
  }
  const pct = typeof job.progress === 'number' ? Math.max(0, Math.min(100, Math.round(job.progress * 100))) : null
  const fileSuffix = job.filename ? ` · ${job.filename}` : ''
  switch ((job.state || '').toLowerCase()) {
    case 'printing':
      return { label: `打印中 ${pct ?? 0}%${fileSuffix}`, tone: 'green', progressPct: pct }
    case 'paused':
      return { label: `已暂停 ${pct ?? 0}%${fileSuffix}`, tone: 'amber', progressPct: pct }
    case 'complete':
      return { label: `已完成${fileSuffix}`, tone: 'blue', progressPct: 100 }
    case 'cancelled':
      return { label: `已取消${fileSuffix}`, tone: 'gray', progressPct: pct }
    case 'error':
      return { label: `打印出错${job.error ? ` · ${job.error}` : fileSuffix}`, tone: 'red', progressPct: pct }
    default:
      return { label: '空闲待命', tone: 'gray', progressPct: null }
  }
}
