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
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { CompactDateTimeRangePicker } from '@/features/usage-logs/components/compact-date-time-range-picker'

export type BalanceMonitorRange = { start?: Date; end?: Date }

const DAY_MS = 24 * 60 * 60 * 1000

/**
 * 余额监控的时间段选择，用的是使用日志的时间选择器。range 为 null 时是默认的
 * 截至现在的 24 小时（随时间滚动）；选过时间段后旁边出现「最近 24 小时」按钮，点它回到默认。
 */
export function BalanceMonitorRangePicker(props: {
  range: BalanceMonitorRange | null
  onChange: (range: BalanceMonitorRange | null) => void
}) {
  const { t } = useTranslation()
  const now = Date.now()

  return (
    <div className='flex flex-wrap items-center gap-2'>
      <CompactDateTimeRangePicker
        start={props.range ? props.range.start : new Date(now - DAY_MS)}
        end={props.range ? props.range.end : new Date(now)}
        className='w-full sm:w-auto'
        onChange={(next) =>
          props.onChange(next.start || next.end ? next : null)
        }
      />
      {props.range && (
        <Button
          type='button'
          variant='ghost'
          size='sm'
          onClick={() => props.onChange(null)}
        >
          {t('Last 24 hours')}
        </Button>
      )}
    </div>
  )
}
