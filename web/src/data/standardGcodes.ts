export interface StandardGcodeItem {
  name: string
  syntax?: string
  description: string
}

export const BUILTIN_GCODE_QUICK_ACTIONS: Array<{ label: string; script: string; hint: string }> = [
  { label: 'STATUS', script: 'STATUS', hint: '查询 Klipper 当前状态' },
  { label: 'GET_POSITION', script: 'GET_POSITION', hint: '读取当前坐标与步进位置' },
  { label: 'QUERY_ENDSTOPS', script: 'QUERY_ENDSTOPS', hint: '读取各轴限位开关状态' },
  { label: 'M105', script: 'M105', hint: '查询喷头与热床温度' },
  { label: 'M84', script: 'M84', hint: '关闭所有步进电机保持力矩' },
]

export const STANDARD_GCODES: StandardGcodeItem[] = [
  { name: 'G0', syntax: 'G0 X<x> Y<y> Z<z> F<速度>', description: '快速空程定位移动' },
  { name: 'G1', syntax: 'G1 X<x> Y<y> Z<z> E<挤出> F<速度>', description: '受控线性插补移动' },
  { name: 'G28', syntax: 'G28 [X] [Y] [Z]', description: '所有轴或指定轴回零' },
  { name: 'G90', syntax: 'G90', description: '切换为绝对坐标模式' },
  { name: 'G91', syntax: 'G91', description: '切换为相对坐标模式' },
  { name: 'G92', syntax: 'G92 [X0] [Y0] [Z0] [E0]', description: '重置当前逻辑坐标原点' },
  { name: 'M18', syntax: 'M18', description: '关闭步进电机（同 M84）' },
  { name: 'M84', syntax: 'M84', description: '关闭所有步进电机保持力矩' },
  { name: 'M104', syntax: 'M104 S<温度>', description: '设置喷头目标温度（不等待）' },
  { name: 'M105', syntax: 'M105', description: '读取当前所有温度传感器数值' },
  { name: 'M106', syntax: 'M106 S<0-255>', description: '开启并调节模型冷却风扇转速' },
  { name: 'M107', syntax: 'M107', description: '关闭模型冷却风扇' },
  { name: 'M109', syntax: 'M109 S<温度>', description: '设置喷头温度并阻塞等待升温完成' },
  { name: 'M112', syntax: 'M112', description: '立即触发紧急停机（Shutdown）' },
  { name: 'M114', syntax: 'M114', description: '报告当前位置坐标' },
  { name: 'M115', syntax: 'M115', description: '查询固件版本与能力信息' },
  { name: 'M140', syntax: 'M140 S<温度>', description: '设置热床目标温度（不等待）' },
  { name: 'M190', syntax: 'M190 S<温度>', description: '设置热床温度并阻塞等待升温完成' },
  { name: 'M204', syntax: 'M204 S<加速度>', description: '设置打印加速度上限' },
  { name: 'M220', syntax: 'M220 S<百分比>', description: '调整进给速度倍率（默认 100）' },
  { name: 'M221', syntax: 'M221 S<百分比>', description: '调整挤出流量倍率（默认 100）' },
  { name: 'M400', syntax: 'M400', description: '等待当前运动规划队列全部完成' },
  { name: 'STATUS', syntax: 'STATUS', description: 'Klipper 报告固件与打印头状态' },
  { name: 'GET_POSITION', syntax: 'GET_POSITION', description: 'Klipper 读取工具头与步进电机精确位置' },
  { name: 'QUERY_ENDSTOPS', syntax: 'QUERY_ENDSTOPS', description: 'Klipper 检查各轴限位开关触发状态' },
  { name: 'BED_MESH_CALIBRATE', syntax: 'BED_MESH_CALIBRATE', description: '执行热床网格自动调平探测' },
  { name: 'PID_CALIBRATE', syntax: 'PID_CALIBRATE HEATER=<名称> TARGET=<温度>', description: '自动整定加热器 PID 参数' },
  { name: 'SET_HEATER_TEMPERATURE', syntax: 'SET_HEATER_TEMPERATURE HEATER=<名称> TARGET=<温度>', description: '设置指定加热器目标温度' },
  { name: 'RESTART', syntax: 'RESTART', description: '重载 Klipper 主机软件并恢复配置' },
  { name: 'FIRMWARE_RESTART', syntax: 'FIRMWARE_RESTART', description: '重启所有 MCU 固件并重新连接' },
  { name: 'SAVE_CONFIG', syntax: 'SAVE_CONFIG', description: '保存校准参数到 printer.cfg 并重启 Klipper' },
]

const HIGH_RISK_WHILE_PRINTING = new Set([
  'G0',
  'G1',
  'G2',
  'G3',
  'G28',
  'G92',
  'M18',
  'M84',
  'M104',
  'M109',
  'M112',
  'M140',
  'M190',
  'RESTART',
  'FIRMWARE_RESTART',
  'SAVE_CONFIG',
  'CANCEL_PRINT',
  'PAUSE',
  'BED_MESH_CALIBRATE',
  'QUAD_GANTRY_LEVEL',
  'Z_TILT_ADJUST',
  'STEPPER_BUZZ',
])

export interface PrintingRiskAssessment {
  risky: boolean
  matchedCommands: string[]
}

/**
 * Assesses whether a G-code script requires confirmation.
 * Per UX requirement, confirmation is ONLY triggered while the printer is actively printing.
 */
export function assessPrintingRisk(script: string, isPrinting: boolean): PrintingRiskAssessment {
  if (!isPrinting) {
    return { risky: false, matchedCommands: [] }
  }
  const matched = new Set<string>()
  for (const rawLine of script.split(/\r?\n/)) {
    const line = rawLine.split(';', 1)[0]?.trim()
    if (!line) continue
    const token = line.split(/\s+/, 1)[0]?.toUpperCase()
    if (!token) continue
    if (HIGH_RISK_WHILE_PRINTING.has(token)) {
      matched.add(token)
    }
  }
  return {
    risky: matched.size > 0,
    matchedCommands: Array.from(matched),
  }
}
