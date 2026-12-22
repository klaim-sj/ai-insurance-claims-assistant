# Metrik tinjauan petugas (Tahap 7)

> **Cara membaca:** Data sintetis, petugas TERSKRIP berdasarkan expected.json, dan model AI TIRUAN. Angka ini membuktikan bahwa metrik dihitung dengan benar dari alur produksi; angka ini BUKAN ukuran perilaku petugas atau mutu saran AI.

Dibuat dengan `make eval-review`. Dataset: `sample-data`, `sample-data/holdout`, `sample-data/holdout2`. 20 klaim demo, 72 keputusan.

## Human correction rate per field

Field yang dikoreksi petugas dibagi field yang nilainya terbaca atau diisi lewat koreksi, pada klaim yang sudah ditinjau. Hanya field yang memunculkan temuan yang dapat dikoreksi, jadi salah baca yang lolos dari aturan tidak terhitung.

| Field | Field bernilai | Dikoreksi | Rasio |
|---|---:|---:|---:|
| amount | 31 | 9 | 29.0% |
| claimant_name | 72 | 12 | 16.7% |
| document_date | 30 | 0 | 0.0% |
| event_date | 38 | 8 | 21.1% |
| nik | 29 | 5 | 17.2% |
| policy_number | 19 | 5 | 26.3% |
| **Total** | 219 | 39 | 17.8% |

## Keputusan per finding_code

Seluruh riwayat dihitung: temuan yang dieskalasi lalu diputuskan supervisor menyumbang dua keputusan.

| finding_code | accept | correct | dismiss | escalate | Total |
|---|---:|---:|---:|---:|---:|
| DATE_INCONSISTENCY | 4 (44.4%) | 1 (11.1%) | 0 (0.0%) | 4 (44.4%) | 9 |
| LOW_QUALITY_DOCUMENT | 3 (100.0%) | 0 (0.0%) | 0 (0.0%) | 0 (0.0%) | 3 |
| MISSING_DOCUMENT | 5 (100.0%) | 0 (0.0%) | 0 (0.0%) | 0 (0.0%) | 5 |
| NAME_MISMATCH | 3 (37.5%) | 1 (12.5%) | 1 (12.5%) | 3 (37.5%) | 8 |
| NEEDS_MANUAL_VERIFICATION | 7 (16.3%) | 36 (83.7%) | 0 (0.0%) | 0 (0.0%) | 43 |
| POLICY_MISMATCH | 3 (75.0%) | 1 (25.0%) | 0 (0.0%) | 0 (0.0%) | 4 |

## Saran AI: diikuti vs diganti

Hanya keputusan yang dibuat saat saran AI tampil. Di laporan ini skrip menganggap menerima/mengoreksi sebagai mengikuti saran, mengabaikan/eskalasi sebagai tindakan lain.

Diikuti 64, diganti 8 (rasio diikuti 88.9%).

| Keputusan | Alasan | Diikuti | Diganti |
|---|---|---:|---:|
| accept | Dokumen tambahan diminta | 8 | 0 |
| accept | Temuan sesuai dengan isi dokumen | 10 | 0 |
| accept | Dokumen sesuai setelah dicek manual | 7 | 0 |
| correct | OCR salah baca | 39 | 0 |
| dismiss | Beda penulisan nama (singkatan/gelar) | 0 | 1 |
| escalate | Perlu pendapat supervisor | 0 | 7 |
