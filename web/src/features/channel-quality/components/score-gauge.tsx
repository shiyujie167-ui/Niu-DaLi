/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
const RADIUS = 52
const CIRCUMFERENCE = 2 * Math.PI * RADIUS

/** Filled with the --tone color of the enclosing element. */
export function ScoreGauge(props: {
  /** Share of the ring that is filled, 0 to 100. */
  value: number
  label: string
  caption: string
}) {
  return (
    <div className='relative size-40 shrink-0'>
      <svg viewBox='0 0 120 120' className='-rotate-90' aria-hidden='true'>
        <circle
          cx='60'
          cy='60'
          r={RADIUS}
          fill='none'
          strokeWidth='9'
          className='stroke-muted'
        />
        <circle
          cx='60'
          cy='60'
          r={RADIUS}
          fill='none'
          strokeWidth='9'
          strokeLinecap='round'
          stroke='var(--tone)'
          strokeDasharray={CIRCUMFERENCE}
          strokeDashoffset={CIRCUMFERENCE * (1 - props.value / 100)}
          // A round cap would still paint a dot at zero.
          opacity={props.value > 0 ? 1 : 0}
          className='transition-[stroke-dashoffset] duration-700 ease-out motion-reduce:transition-none'
        />
      </svg>
      <div className='absolute inset-0 flex flex-col items-center justify-center'>
        <span className='text-4xl font-semibold tracking-tight tabular-nums'>
          {props.label}
        </span>
        <span className='text-muted-foreground mt-0.5 text-xs'>
          {props.caption}
        </span>
      </div>
    </div>
  )
}
