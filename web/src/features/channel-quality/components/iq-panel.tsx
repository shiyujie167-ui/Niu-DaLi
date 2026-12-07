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

import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { cn } from '@/lib/utils'

import { STATE_META, TONE_STYLES } from '../constants'
import { dimensionsOf } from '../lib/radar'
import type { CheckState, IQItem, QualityCheck } from '../types'
import { StateIcon } from './check-state'
import { IQRadar } from './iq-radar'
import { Rise } from './motion-primitives'

function itemState(item: IQItem): CheckState {
  if (!item.answered) return 'unknown'
  return item.correct ? 'pass' : 'fail'
}

export function IQPanel(props: { check: QualityCheck | undefined }) {
  const { t } = useTranslation()
  const { check } = props
  const items = (check?.metrics?.items ?? []) as IQItem[]
  if (!check || items.length === 0) return null
  const dimensions = dimensionsOf(items)
  return (
    <Rise>
      <Card
        className={cn(
          'h-full',
          TONE_STYLES[STATE_META[check.status].tone].variable
        )}
      >
        <CardHeader>
          <CardTitle>{t('Reasoning test')}</CardTitle>
          <CardDescription>
            {t('New numbers every time, graded by the gateway.')}
          </CardDescription>
        </CardHeader>
        <CardContent className='flex flex-col gap-4'>
          <IQRadar dimensions={dimensions} />
          <div className='grid gap-x-6 gap-y-3 sm:grid-cols-2'>
            {dimensions.map((dimension) => (
              <div key={dimension.name}>
                <h4 className='text-muted-foreground text-xs font-medium'>
                  {t(dimension.name)}
                </h4>
                <ul>
                  {dimension.items.map((item) => (
                    <li
                      key={item.name}
                      className='flex items-start gap-2 py-1 text-sm'
                    >
                      <StateIcon state={itemState(item)} className='mt-0.5' />
                      <span className='min-w-0 flex-1'>
                        <span className='block truncate'>{t(item.name)}</span>
                        {item.answered && !item.correct && (
                          <span className='text-muted-foreground block font-mono text-xs break-all'>
                            {t('{{stated}}, correct: {{expected}}', {
                              stated: item.stated || '–',
                              expected: item.expected,
                            })}
                          </span>
                        )}
                      </span>
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </div>
        </CardContent>
      </Card>
    </Rise>
  )
}
