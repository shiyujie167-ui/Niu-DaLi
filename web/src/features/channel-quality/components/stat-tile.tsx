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
import type { ReactNode } from 'react'

import { cn } from '@/lib/utils'

export function StatTile(props: {
  label: string
  /** Nothing for a value that is not known. */
  children?: ReactNode
  unit?: string
  className?: string
}) {
  return (
    <div
      className={cn(
        'bg-background/60 rounded-lg border px-3 py-2.5 backdrop-blur-xs',
        props.className
      )}
    >
      <div className='text-muted-foreground truncate text-xs'>
        {props.label}
      </div>
      <div className='mt-0.5 truncate text-lg font-semibold tabular-nums'>
        {props.children ?? '–'}
        {props.children != null && props.unit && (
          <span className='text-muted-foreground ms-1 text-xs font-normal'>
            {props.unit}
          </span>
        )}
      </div>
    </div>
  )
}
