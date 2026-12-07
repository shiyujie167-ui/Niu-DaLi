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
import { ChevronRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { IconBadge } from '@/components/ui/icon-badge'
import { cn } from '@/lib/utils'

import { DOMAINS, STATE_META, TONE_STYLES } from '../constants'
import { checkState, countStates } from '../lib/quality-state'
import type { CheckId, QualityState } from '../types'
import { StateIcon } from './check-state'

export function DomainMatrix(props: {
  state: QualityState
  onSelect: (id: CheckId) => void
}) {
  const { t } = useTranslation()
  return (
    <div className='grid gap-4 md:grid-cols-2 xl:grid-cols-3'>
      {DOMAINS.map((domain) => {
        const Icon = domain.icon
        const ids = domain.checks.map((check) => check.id)
        const counts = countStates(props.state, ids)
        return (
          <Card key={domain.id} size='sm'>
            <CardContent className='flex flex-col gap-2'>
              <div className='flex items-center gap-2.5 px-1'>
                <IconBadge size='sm'>
                  <Icon aria-hidden='true' />
                </IconBadge>
                <h3 className='min-w-0 flex-1 truncate font-medium'>
                  {t(domain.labelKey)}
                </h3>
                <span
                  className='flex gap-1'
                  role='img'
                  aria-label={t(
                    '{{pass}} passed, {{warn}} warnings, {{fail}} failed',
                    { pass: counts.pass, warn: counts.warn, fail: counts.fail }
                  )}
                >
                  {ids.map((id) => {
                    const state = checkState(props.state, id)
                    return (
                      <span
                        key={id}
                        className={cn(
                          'size-2.5 rounded-[3px]',
                          TONE_STYLES[STATE_META[state].tone].solid,
                          state === 'pending' && 'opacity-30',
                          state === 'running' &&
                            'animate-pulse motion-reduce:animate-none'
                        )}
                      />
                    )
                  })}
                </span>
              </div>
              {domain.checks.map((check) => {
                const result = props.state.checks[check.id]
                return (
                  <Button
                    key={check.id}
                    variant='ghost'
                    disabled={!result}
                    onClick={() => props.onSelect(check.id)}
                    className='h-auto justify-start gap-2.5 px-1 py-1.5 text-start whitespace-normal disabled:opacity-100'
                  >
                    <StateIcon
                      state={checkState(props.state, check.id)}
                      className='mt-0.5 self-start'
                    />
                    <span className='min-w-0 flex-1'>
                      <span className='block truncate'>
                        {t(check.labelKey)}
                      </span>
                      {result?.summary && (
                        <span className='text-muted-foreground mt-0.5 line-clamp-2 text-xs leading-relaxed font-normal'>
                          {t(result.summary.key, result.summary.params)}
                        </span>
                      )}
                    </span>
                    {result && (
                      <ChevronRight
                        aria-hidden='true'
                        className='text-muted-foreground'
                      />
                    )}
                  </Button>
                )
              })}
            </CardContent>
          </Card>
        )
      })}
    </div>
  )
}
