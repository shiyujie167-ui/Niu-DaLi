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

import type { CheckState, IQItem, QualityCheck } from '../types'
import { StateIcon } from './check-state'

function itemState(item: IQItem): CheckState {
  if (!item.answered) return 'unknown'
  return item.correct ? 'pass' : 'fail'
}

export function IQPanel(props: { check: QualityCheck | undefined }) {
  const { t } = useTranslation()
  const items = (props.check?.metrics?.items ?? []) as IQItem[]
  if (items.length === 0) return null
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('Reasoning test')}</CardTitle>
        <CardDescription>
          {t('New numbers every time, graded by the gateway.')}
        </CardDescription>
      </CardHeader>
      <CardContent>
        <ul className='divide-y'>
          {items.map((item) => (
            <li
              key={item.name}
              className='flex items-center gap-2.5 py-2 first:pt-0 last:pb-0'
            >
              <StateIcon state={itemState(item)} />
              <span className='min-w-0 flex-1 truncate'>{t(item.name)}</span>
              <span className='text-muted-foreground max-w-[55%] truncate font-mono text-xs'>
                {item.correct || !item.answered
                  ? item.expected
                  : t('{{stated}}, correct: {{expected}}', {
                      stated: item.stated || '–',
                      expected: item.expected,
                    })}
              </span>
            </li>
          ))}
        </ul>
      </CardContent>
    </Card>
  )
}
