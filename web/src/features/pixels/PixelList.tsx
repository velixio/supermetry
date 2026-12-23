import { ChevronDownIcon, Trash2Icon } from 'lucide-react'

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'

import { copyWithToast } from '@/lib/copyWithToast'

import { useDeletePixel, useUpdatePixel, type Pixel } from './api'
import { formatViews } from './format'
import { pagesSitePixels } from '@/messages/pagesSitePixels'
import { pixelSnippets } from './snippets'

export function PixelList({ siteId, pixels, homepage }: { siteId: number; pixels: Pixel[]; homepage: string }) {
  const t = pagesSitePixels.list
  const update = useUpdatePixel(siteId)
  const remove = useDeletePixel(siteId)
  return (
    <section aria-labelledby="pixel-list-title" className="rounded-lg bg-card">
      <div className="p-4"><h2 className="font-medium" id="pixel-list-title">{t.title}</h2></div>
      {pixels.length === 0 ? <p className="p-6 text-sm text-muted-foreground">{t.empty}</p> : (
        <Table>
          <TableHeader><TableRow><TableHead>{t.columns.name}</TableHead><TableHead>{t.columns.total}</TableHead><TableHead>{t.columns.last30}</TableHead><TableHead>{t.columns.enabled}</TableHead><TableHead>{t.columns.badge}</TableHead><TableHead><span className="sr-only">{t.columns.actions}</span></TableHead></TableRow></TableHeader>
          <TableBody>
            {pixels.map((pixel) => {
              const snippets = pixelSnippets(pixel, homepage)
              return (
                <TableRow key={pixel.id}>
                  <TableCell className="font-medium">{pixel.name}</TableCell>
                  <TableCell className="tabular-nums">{formatViews(pixel.total)}</TableCell>
                  <TableCell className="tabular-nums">{formatViews(pixel.views_30d)}</TableCell>
                  <TableCell><Switch aria-label={t.enabledLabel(pixel.name)} checked={pixel.enabled} disabled={update.isPending} onCheckedChange={(enabled) => update.mutate({ id: pixel.id, enabled })} /></TableCell>
                  <TableCell><img src={`${pixel.svg_url}?preview=1`} alt={t.badgePreview(pixel.name)} height={20} /></TableCell>
                  <TableCell>
                    <div className="flex justify-end gap-1">
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild><Button variant="outline" size="sm" aria-label={t.copyMenuLabel}>{t.copy} <ChevronDownIcon /></Button></DropdownMenuTrigger>
                        <DropdownMenuContent align="end">
                          <DropdownMenuItem onSelect={() => void copyWithToast(snippets.linkedMarkdown, t.copyLinkedMarkdown)}>{t.copyLinkedMarkdown}</DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => void copyWithToast(snippets.statsMarkdown, t.copyStatsBadge)}>{t.copyStatsBadge}</DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => void copyWithToast(snippets.markdown, t.copyMarkdown)}>{t.copyMarkdown}</DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => void copyWithToast(snippets.invisibleMarkdown, t.copyInvisible)}>{t.copyInvisible}</DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => void copyWithToast(snippets.html, t.copyHtml)}>{t.copyHtml}</DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                      <AlertDialog>
                        <AlertDialogTrigger asChild><Button variant="ghost" size="icon-sm" aria-label={t.deleteLabel(pixel.name)}><Trash2Icon /></Button></AlertDialogTrigger>
                        <AlertDialogContent>
                          <AlertDialogHeader><AlertDialogTitle>{t.deleteTitle(pixel.name)}</AlertDialogTitle><AlertDialogDescription>{t.deleteDescription}</AlertDialogDescription></AlertDialogHeader>
                          <AlertDialogFooter><AlertDialogCancel>{t.cancel}</AlertDialogCancel><AlertDialogAction variant="destructive" onClick={() => remove.mutate(pixel.id)}>{t.deletePixel}</AlertDialogAction></AlertDialogFooter>
                        </AlertDialogContent>
                      </AlertDialog>
                    </div>
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      )}
    </section>
  )
}
