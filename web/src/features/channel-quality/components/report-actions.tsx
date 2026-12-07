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
import { Download, ExternalLink, FileJson, Printer } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { toIntlLocale } from '@/i18n/languages'

import {
  reportFileName,
  reportHtml,
  reportJson,
  type ReportOptions,
} from '../lib/report-export'
import type { QualityReport, QualityState } from '../types'

function objectUrl(text: string, type: string): string {
  const url = URL.createObjectURL(new Blob([text], { type }))
  // Long enough for the new tab or the download to read it.
  setTimeout(() => URL.revokeObjectURL(url), 60_000)
  return url
}

function download(text: string, type: string, name: string) {
  const link = document.createElement('a')
  link.href = objectUrl(text, type)
  link.download = name
  link.click()
}

/** Print through a hidden frame: a new window could be blocked as a pop-up. */
function printHtml(html: string) {
  const frame = document.createElement('iframe')
  frame.style.cssText = 'position:fixed;width:0;height:0;border:0'
  frame.srcdoc = html
  frame.addEventListener('load', () => {
    const view = frame.contentWindow
    view?.addEventListener('afterprint', () => frame.remove())
    view?.print()
  })
  document.body.append(frame)
}

export function ReportActions(props: {
  state: QualityState
  report: QualityReport
  anonymous: boolean
  onAnonymousChange: (anonymous: boolean) => void
}) {
  const { t, i18n } = useTranslation()
  const options: ReportOptions = {
    state: props.state,
    report: props.report,
    anonymous: props.anonymous,
    t,
    language: toIntlLocale(i18n.resolvedLanguage || i18n.language) ?? 'en',
  }

  return (
    <>
      <Label className='text-muted-foreground flex items-center gap-2 text-xs font-normal'>
        <Switch
          checked={props.anonymous}
          onCheckedChange={props.onAnonymousChange}
        />
        {t('Hide channel name')}
      </Label>
      <div className='flex flex-wrap gap-2'>
        <Button
          variant='outline'
          size='sm'
          onClick={() =>
            window.open(objectUrl(reportHtml(options), 'text/html'), '_blank')
          }
        >
          <ExternalLink aria-hidden='true' />
          {t('Open report')}
        </Button>
        <Button
          variant='outline'
          size='sm'
          onClick={() => printHtml(reportHtml(options))}
        >
          <Printer aria-hidden='true' />
          PDF
        </Button>
        <Button
          variant='outline'
          size='sm'
          onClick={() =>
            download(
              reportJson(options),
              'application/json',
              reportFileName(options, 'json')
            )
          }
        >
          <FileJson aria-hidden='true' />
          JSON
        </Button>
        <Button
          size='sm'
          onClick={() =>
            download(
              reportHtml(options),
              'text/html',
              reportFileName(options, 'html')
            )
          }
        >
          <Download aria-hidden='true' />
          {t('Download report')}
        </Button>
      </div>
    </>
  )
}
