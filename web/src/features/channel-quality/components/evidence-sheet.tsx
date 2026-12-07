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
import { ChevronDown } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import {
  sideDrawerContentClassName,
  sideDrawerFormClassName,
  sideDrawerHeaderClassName,
} from '@/components/drawer-layout'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'

import { CHECK_LABEL_KEYS } from '../lib/catalog'
import type { Exchange, QualityCheck } from '../types'
import { StatePill } from './check-state'
import { ConditionList } from './condition-list'

function JsonBlock(props: { title: string; value: unknown }) {
  const text =
    typeof props.value === 'string'
      ? props.value
      : JSON.stringify(props.value, null, 2)
  return (
    <div>
      <div className='text-muted-foreground flex items-center justify-between text-xs'>
        {props.title}
        <CopyButton value={text} size='sm' />
      </div>
      <pre className='bg-muted/60 max-h-80 overflow-auto rounded-lg p-3 text-xs leading-relaxed break-words whitespace-pre-wrap'>
        {text}
      </pre>
    </div>
  )
}

function ExchangeItem(props: { exchange: Exchange; open: boolean }) {
  const { t } = useTranslation()
  const { request, response, headers, events, error } = props.exchange
  return (
    <Collapsible
      defaultOpen={props.open}
      className='group/exchange rounded-lg border'
    >
      <CollapsibleTrigger className='flex w-full items-center gap-3 px-3 py-2.5 text-start text-sm'>
        <span className='min-w-0 flex-1 truncate font-medium'>
          {props.exchange.label}
        </span>
        <span className='text-muted-foreground font-mono text-xs tabular-nums'>
          HTTP {props.exchange.status || '–'} · {props.exchange.latency_ms} ms
        </span>
        <ChevronDown
          aria-hidden='true'
          className='text-muted-foreground size-4 transition-transform group-data-open/exchange:rotate-180'
        />
      </CollapsibleTrigger>
      <CollapsibleContent className='flex flex-col gap-3 border-t p-3'>
        {error && (
          <p className='text-destructive text-xs break-words'>{error}</p>
        )}
        <JsonBlock title={t('Request')} value={request} />
        {response != null && (
          <JsonBlock title={t('Response')} value={response} />
        )}
        {events && <JsonBlock title={t('Streaming events')} value={events} />}
        {headers && <JsonBlock title={t('Response headers')} value={headers} />}
      </CollapsibleContent>
    </Collapsible>
  )
}

export function EvidenceSheet(props: {
  check: QualityCheck | null
  onClose: () => void
}) {
  const { t } = useTranslation()
  const check = props.check
  const evidence = check?.evidence ?? []
  return (
    <Sheet
      open={check != null}
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
    >
      <SheetContent className={sideDrawerContentClassName('sm:max-w-2xl')}>
        {check && (
          <>
            <SheetHeader className={sideDrawerHeaderClassName()}>
              <SheetTitle className='flex items-center gap-2 pe-8'>
                {t(CHECK_LABEL_KEYS[check.id])}
                <StatePill state={check.status} />
              </SheetTitle>
              <SheetDescription>
                {check.summary
                  ? t(check.summary.key, check.summary.params)
                  : null}
              </SheetDescription>
            </SheetHeader>
            <div className={sideDrawerFormClassName('gap-3')}>
              {check.items && <ConditionList items={check.items} />}
              {check.metrics && (
                <JsonBlock title={t('Measurements')} value={check.metrics} />
              )}
              {evidence.map((exchange, index) => (
                <ExchangeItem
                  // oxlint-disable-next-line react/no-array-index-key -- Labels repeat when a request is retried, and the list never changes.
                  key={`${check.id}-${index}`}
                  exchange={exchange}
                  open={index === 0}
                />
              ))}
              {evidence.length === 0 && (
                <p className='text-muted-foreground text-sm'>
                  {t('This check sent no request of its own.')}
                </p>
              )}
            </div>
          </>
        )}
      </SheetContent>
    </Sheet>
  )
}
