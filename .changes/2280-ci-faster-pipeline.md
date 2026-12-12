### CI

- Pipeline PR jauh lebih cepat (terukur 16½ menit → ~9–10 menit): race detector sekarang hanya menjalankan package yang berubah di PR (full sweep tetap di push ke `main` dan nightly), coverage melebur ke job `test` alih-alih menjalankan suite dua kali, dashboard E2E di-shard 4 job paralel, `make cross` dan sweep portabilitas berjalan sebagai dua job paralel, `integration` hanya memakai `-race` bila PR menyentuh package concurrency-critical, dan dua job tidak lagi membayar build SPA penuh atau kompilasi ulang `govulncheck`/`actionlint` setiap run.
