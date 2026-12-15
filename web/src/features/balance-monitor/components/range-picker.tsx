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
import { getEndOfDay, getStartOfDay } from '@/lib/time'

export type BalanceMonitorRange = { start?: Date; end?: Date }

/**
 * 余额监控的时间段选择，用的是使用日志的时间选择器。range 为 null 时是默认的
 * 今天 0 点到现在（随时间滚动）；选过时间段后旁边出现「今天」按钮，点它回到默认。
 */
export function BalanceMonitorRangePicker(props: {
  range: BalanceMonitorRange | null
  onChange: (range: BalanceMonitorRange | null) => void
}) {
  const { t } = useTranslation()

  const change = (next: BalanceMonitorRange) => {
    // 日历里的「今天」选到 23:59:59 为止，和默认是同一天，按默认处理才会一直跟着当前时间。
    const isToday =
      next.start?.getTime() === getStartOfDay().getTime() &&
      next.end?.getTime() === getEndOfDay().getTime()
    const isEmpty = !next.start && !next.end
    props.onChange(isToday || isEmpty ? null : next)
  }

  return (
    <div className='flex flex-wrap items-center gap-2'>
      <CompactDateTimeRangePicker
        start={props.range ? props.range.start : getStartOfDay()}
        end={props.range ? props.range.end : new Date()}
        className='w-full sm:w-auto'
        onChange={change}
      />
      {props.range && (
        <Button
          type='button'
          variant='ghost'
          size='sm'
          onClick={() => props.onChange(null)}
        >
          {t('Today')}
        </Button>
      )}
    </div>
  )
}
