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
import {
  Card,
  CardAction,
  CardContent,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { formatDateTimeStr } from '@/lib/format'
import { cn } from '@/lib/utils'

import { LEVEL_META, TONE_STYLES } from '../constants'
import type { RecentTest } from '../hooks/use-recent-tests'

export function RecentTests(props: {
  recent: RecentTest[]
  onClear: () => void
}) {
  const { t } = useTranslation()
  if (props.recent.length === 0) return null
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('Recent tests')}</CardTitle>
        <CardAction>
          <Button variant='ghost' size='sm' onClick={props.onClear}>
            {t('Clear')}
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent>
        <ul className='grid gap-2 sm:grid-cols-2 xl:grid-cols-4'>
          {props.recent.map((test) => {
            const level = LEVEL_META[test.level]
            return (
              <li
                key={`${test.at}-${test.name}`}
                className='flex items-center gap-3 rounded-lg border px-3 py-2'
              >
                <span
                  title={t(level.labelKey)}
                  className={cn(
                    'flex size-9 shrink-0 items-center justify-center rounded-lg text-sm font-semibold tabular-nums',
                    TONE_STYLES[level.tone].soft
                  )}
                >
                  {test.level === 'unreachable' ? '–' : test.score}
                </span>
                <span className='min-w-0 text-xs'>
                  <span className='block truncate text-sm'>{test.name}</span>
                  <span className='text-muted-foreground block truncate'>
                    {test.model} · {formatDateTimeStr(new Date(test.at))}
                  </span>
                </span>
              </li>
            )
          })}
        </ul>
      </CardContent>
    </Card>
  )
}
