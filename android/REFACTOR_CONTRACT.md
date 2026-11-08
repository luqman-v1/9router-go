# Kontrak refactor: Activity → Fragment

Repo: `D:/OrcaCode/9router-go/apk-android/android` (Go module terpisah, bukan bagian 9router-go root).

## Goal

Konversi 4 activity native menjadi fragment supaya bisa di-host di dalam satu
`AppHostActivity` yang punya bottom navigation 2 tab: **App** (host 4 fragment
native + drawer kecil) dan **Dashboard** (WebView).

## Aturan umum konversi (WAJIB)

1. **Class declaration**
   - `class XActivity : AppCompatActivity()` → `class XFragment : Fragment()`
   - `override fun onCreate(savedInstanceState: Bundle?)` → `override fun onCreateView(inflater: LayoutInflater, container: ViewGroup?, savedInstanceState: Bundle?): View?`
   - `setContentView(R.layout.x)` → `return inflater.inflate(R.layout.x, container, false)`
   - Simpan root view: `private var root: View? = null`, return di onCreateView.
   - `override fun onDestroyView()` → set `root = null` (cegah leak).

2. **findViewById**
   - Setiap `findViewById<T>(R.id.y)` → tambahkan `root?.findViewById<T>(R.id.y) ?: error("...")`
     ATAU lebih baik: buat helper privat `private fun <T : View> find(id: Int): T = requireView().findViewById(id)`.
     Untuk `ReachabilitySection` / `DashboardSettingsSection` yang butuh View sebagai argumen constructor, pakai `requireView().findViewById(...)`.

3. **Context references**
   - `this` sebagai Context/Activity → `requireContext()`
   - `this` di `Toast.makeText(this, ...)` → `requireContext()`
   - `getString(...)` → `requireContext().getString(...)` atau tetap `getString` (Fragment punya getString)
   - `resources` → `requireContext().resources`
   - `assets` → `requireContext().assets`

4. **Lifecycle**
   - `onResume()` → tetap `override fun onResume()`, tapi sebut `super.onResume()`.
   - `onPause()` → tetap.
   - `onActivityResult(requestCode, resultCode, data)` → tetap override di Fragment.
     **CATATAN**: Fragment.onActivityResult terdeprecasi tapi masih jalan. JANGAN ubah ke ActivityResultLauncher kecuali sudah ada. Pertahankan mekanisme yang ada (registerForActivityResult tetap di Fragment diperbolehkan, tapi JANGAN refactor onActivityResult lama yang masih jalan).
   - `runOnUiThread { }` → `requireActivity().runOnUiThread { }` atau `view?.post { }`
   - `startActivity(Intent(this, X::class.java))` → **HAPUS SEMUA**. Fragment di-host di activity yang sama; navigasi antar fragment native di-handle host. Untuk navigasi ke fragment lain, panggil callback dari host: `(requireActivity() as AppHostActivity).showAppScreen(AppHostActivity.AppScreen.SETTINGS)` (lihat bawah).
   - `lifecycleScope` → `viewLifecycleOwner.lifecycleScope` (bukan lifecycleScope Fragment — beda lifecycle saat view di-recreate).

5. **Drawer — HAPUS SEMUA**
   - Semua referensi `NavDrawer`, `drawer = NavDrawer(...)`, `drawer.attach()`, `drawer.refreshVersion()` → **hapus**.
   - Field `private lateinit var drawer: NavDrawer` → hapus.
   - Import `androidx.appcompat.app.AppCompatActivity` → hapus.
   - Layout: root `DrawerLayout` di layout activity harus diganti jadi layout fragment sederhana (lihat bawah).

6. **Layout**
   - Copy layout `activity_x.xml` → `fragment_x.xml` dengan perubahan:
     - Root: HAPUS `androidx.drawerlayout.widget.DrawerLayout` wrapper.
       Root baru: `<FrameLayout xmlns:android=... android:layout_width="match_parent" android:layout_height="match_parent">` yang berisi konten lama (LinearLayout/ScrollView isi) — TAPI lebih simpel: pakai root `<LinearLayout orientation="vertical">` langsung dengan konten lama di dalamnya.
     - HAPUS `<include android:id="@+id/app_bar" layout="@layout/view_app_bar" />` — app bar milik host sekarang.
     - HAPUS `<com.google.android.material.navigation.NavigationView ...>` — drawer milik host.
     - Pertahankan SEMUA view lain dengan ID sama persis.
   - Simpan layout baru sebagai `app/src/main/res/layout/fragment_x.xml`.
   - Layout lama `activity_x.xml` — **hapus** kalau tidak ada activity lain yang pakai.
   - Untuk tombol yang membuka activity lain (`openDashboardButton`, `settingsButton` di Home) — **hapus tombolnya** kalau sudah redundan (mis. Home sudah tidak butuh tombol "Open dashboard" karena ada tab). Kalau tombolnya bukan redundan, ganti supaya panggil callback host.

7. **AppHostActivity API (host yang akan dibuat)**
   ```kotlin
   class AppHostActivity : AppCompatActivity() {
       enum class AppScreen { HOME, SETTINGS, LOGS, ABOUT }
       fun showAppScreen(screen: AppScreen)
       fun showDashboard()
   }
   ```
   - Fragment native memanggil `(requireActivity() as AppHostActivity).showAppScreen(AppHostActivity.SETTINGS)` untuk navigasi.
   - DashboardFragment tidak perlu navigasi ke app (dashboard isi sendiri).

8. **Widget/import Fragment**
   - `import androidx.fragment.app.Fragment`
   - Kalau pakai `requireActivity()`, import tidak perlu.
   - Untuk `viewLifecycleOwner`: `import androidx.lifecycle.viewLifecycleOwner` (sudah ada di lifecycle-runtime-ktx).

9. **Yang TIDAK boleh berubah**
   - Logika bisnis: semua fungsi privat lain (refreshStatus, save, validate, loadSystemStats, dll) tetap.
   - String resource, drawable, style references tetap.
   - `ReachabilitySection`, `DashboardSettingsSection`, `ThemeController`, `GatewayConfig`, dll tetap dipakai apa adanya.
   - **ThemeController.apply()** memanggil `recreate()` pada activity. Di fragment, `AppCompatDelegate.setDefaultNightMode` atau `activity?.recreate()` — cek implementasi ThemeController dulu; kalau dia `recreate()` activity, itu akan recreate host activity dan OK.

10. **Robolectric test** (`app/src/test/`)
    - `HomeLayoutTest.kt`, `SettingsLayoutTest.kt` — test inflate layout. Update ke `fragment_home.xml` / `fragment_settings.xml`.
    - Test yang memanggil `activity.setContentView` atau `ActivityScenario` → ganti supaya inflate fragment layout langsung dengan `LayoutInflater.from(context).inflate(R.layout.fragment_x, null)`.
    - `NavDrawerTest.kt` — hapus atau update kalau menguji drawer destination yang hilang.

## Per-file target

| File lama | File baru | Layout lama | Layout baru |
|---|---|---|---|
| `LauncherActivity.kt` | `HomeFragment.kt` | `activity_launcher.xml` | `fragment_home.xml` |
| `SettingsActivity.kt` | `SettingsFragment.kt` | `activity_settings.xml` | `fragment_settings.xml` |
| `LogActivity.kt` | `LogsFragment.kt` | `activity_log.xml` | `fragment_logs.xml` |
| `AboutActivity.kt` | `AboutFragment.kt` | `activity_about.xml` | `fragment_about.xml` |
| `MainActivity.kt` | `DashboardFragment.kt` | `activity_main.xml` | `fragment_dashboard.xml` |

Catatan penamaan: Home/Settings/Logs/About sudah Anda minta urutannya demikian di sidebar.

## Acceptance criteria

1. `gradlew :app:compileDebugKotlin` sukses.
2. `gradlew :app:testDebugUnitTest` sukses (semua test existing lulus, test layout di-update).
3. Tidak ada referensi ke `NavDrawer`, `LauncherActivity`, `SettingsActivity`, `LogActivity`, `AboutActivity`, `MainActivity` di `app/src/main` (kecuali AppHostActivity sendiri yang akan dibuat terpisah).
4. Tidak ada referensi ke `activity_launcher.xml`, `activity_settings.xml`, `activity_log.xml`, `activity_about.xml`, `activity_main.xml` di kode/test.
