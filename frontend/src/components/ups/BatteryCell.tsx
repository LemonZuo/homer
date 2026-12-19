import { useId, type CSSProperties } from 'react'

import { LEVEL_META, batteryLevel } from './constants'
import type { PowerSource } from './types'

// 电量 >0 时液面至少画这么高，避免 3% 这类低电量只剩一条看不见的细线。
const MIN_FILL = 3
// 充电角标：圆心贴电池右上角，略微探出边界（svg 设了 overflow: visible）
const BADGE_X = 45
const BADGE_Y = 5
const BADGE_R = 8.5
const BOLT_PATH = 'M13 2 L3 14 L12 14 L11 22 L21 10 L12 10 L13 2 Z' // 24×24 坐标系

export function BatteryCell({
  percent,
  powerSource = 'unknown',
  charging = false,
}: {
  percent: number
  powerSource?: PowerSource
  charging?: boolean
}) {
  const hasData = percent >= 0
  const safe = hasData ? Math.max(0, Math.min(100, percent)) : 0
  const level = hasData ? batteryLevel(safe) : null
  const tone = level ? LEVEL_META[level] : null

  const W = 50
  const H = 60
  const r = 10
  const fillH = hasData && safe > 0 ? Math.max(MIN_FILL, (safe / 100) * H) : 0
  const fillTop = H - fillH

  const uid = useId().replace(/:/g, '')
  const gradId = `bat-${uid}-g`
  const clipId = `bat-${uid}-c`
  const showRise = charging && fillH > 0

  // 动效只给异常：battery 2s 脉动、low_battery 1.1s 急闪；市电 / 未知保持静止，
  // 满屏正常卡片不动，异常闪烁才足够醒目。
  const showBlink = hasData && (powerSource === 'battery' || powerSource === 'low_battery')
  const blinkDur = powerSource === 'low_battery' ? '1.1s' : '2s'

  return (
    <svg
      width={W}
      height={H}
      viewBox={`0 0 ${W} ${H}`}
      className="shrink-0 text-muted-foreground"
      style={{ overflow: 'visible' }}
      aria-label={hasData ? `电量 ${safe}%${charging ? '，充电中' : ''}` : '电量未知'}
    >
      <defs>
        {tone && (
          <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor={tone.top} />
            <stop offset="100%" stopColor={tone.bot} />
          </linearGradient>
        )}
        <clipPath id={clipId}>
          <rect x={0} y={0} width={W} height={H} rx={r} ry={r} />
        </clipPath>
      </defs>

      {/* 空槽：低电量档染一层淡 rose，整颗电池一眼就是"快没电了"（0% 液面为空时也能看出来） */}
      <rect
        width={W}
        height={H}
        rx={r}
        ry={r}
        fill={level === 'low' ? LEVEL_META.low.top : 'currentColor'}
        opacity={level === 'low' ? 0.14 : 0.1}
      />

      <g clipPath={`url(#${clipId})`}>
        {fillH > 0 && (
          // 充电时整块液面从底部推上来（见 index.css 的 charge-rise）；静态就是当前液位
          <rect
            x={0}
            y={fillTop}
            width={W}
            height={fillH}
            fill={`url(#${gradId})`}
            className={showRise ? 'motion-safe:animate-charge-rise' : undefined}
            style={showRise ? ({ '--rise-from': `${fillH}px` } as CSSProperties) : undefined}
          >
            {showBlink && (
              <animate
                attributeName="opacity"
                values="1;0.55;1"
                dur={blinkDur}
                repeatCount="indefinite"
              />
            )}
          </rect>
        )}
      </g>

      {/* 充电角标：黄底深色闪电，静态不闪；描边用卡片底色做"镂空"，和电池外壳 / 液面分开。
          只会压在电池右上角——那里要么是空槽，要么是 >80% 的青色液面，不会和黄/红液面撞色。 */}
      {hasData && charging && (
        <g aria-hidden>
          <circle cx={BADGE_X} cy={BADGE_Y} r={BADGE_R} fill="#facc15" strokeWidth={2} className="stroke-card" />
          <path d={BOLT_PATH} transform={`translate(${BADGE_X - 6} ${BADGE_Y - 6}) scale(0.5)`} fill="#422006" />
        </g>
      )}

      {!hasData && (
        <text
          x={W / 2}
          y={H / 2 + 4}
          textAnchor="middle"
          fontSize={12}
          fill="currentColor"
          opacity={0.5}
        >
          —
        </text>
      )}
    </svg>
  )
}
