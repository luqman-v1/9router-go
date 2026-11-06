package go.ninerouter.app

import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.File
import java.util.zip.ZipEntry
import java.util.zip.ZipInputStream
import java.util.zip.ZipOutputStream
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Covers exporting and restoring a gateway database.
 *
 * The cases that matter are the ones where a bug destroys data: an archive that
 * carries the WAL sidecar (so a restore does not roll the database back to an
 * older state), a restore of a file that is not a backup (which must leave the
 * live database alone), and a WAL left behind after a restore (which would apply
 * yesterday's pages on top of the restored database).
 *
 * No Android types are involved, so this runs as a plain JVM test: the class
 * under test takes `File` and streams, which is what makes it testable at all.
 */
class DataDirBackupTest {

    /**
     * A directory unique to this test method.
     *
     * `createTempFile(...).parentFile` returns the system temp directory for
     * every call, which made all the tests share one `Temp/db`: the first test
     * to run left a database behind and the next one restored into it, so
     * assertions passed or failed depending on execution order. The name comes
     * from the test, which makes an ordering bug visible instead of invisible.
     */
    private fun uniqueDir(tag: String): File =
        File(System.getProperty("java.io.tmpdir"), "ddb-$tag-${System.nanoTime()}").apply { mkdirs() }

    /** A database directory with all three SQLite files present. */
    private fun dbDir(dir: File): File {
        val db = File(dir, "db")
        db.mkdirs()
        File(db, "data.sqlite").writeText("database-bytes")
        File(db, "data.sqlite-wal").writeText("wal-bytes")
        File(db, "data.sqlite-shm").writeText("shm-bytes")
        return db
    }

    @Test
    fun `an export carries the database and its WAL sidecar together`() {
        val db = dbDir(uniqueDir("src1"))
        val out = ByteArrayOutputStream()

        val result = DataDirBackup.export(db, out)

        assertTrue("expected an export, got $result", result is DataDirBackup.Result.Exported)
        val names = ZipInputStream(ByteArrayInputStream(out.toByteArray())).use { zip ->
            val found = mutableListOf<String>()
            var entry = zip.nextEntry
            while (entry != null) {
                found += entry.name
                zip.closeEntry()
                entry = zip.nextEntry
            }
            found
        }
        // The WAL is part of the database's current state. An archive without it
        // restores a database that has lost every recent write.
        assertTrue("archive must carry the WAL sidecar, had $names", names.contains("data.sqlite-wal"))
        assertTrue("archive must carry the database", names.contains("data.sqlite"))
    }

    @Test
    fun `an export with no database fails rather than writing an empty archive`() {
        val empty = uniqueDir("no-db")
        empty.mkdirs()

        val result = DataDirBackup.export(File(empty, "db"), ByteArrayOutputStream())

        // An empty archive would restore into a database with no tables, which is
        // worse than saying there is nothing to back up.
        assertTrue("expected a failure, got $result", result is DataDirBackup.Result.Failed)
    }

    @Test
    fun `a restore brings back the database, the WAL and the shm`() {
        val source = dbDir(uniqueDir("src2"))
        val archive = ByteArrayOutputStream()
        DataDirBackup.export(source, archive)

        // A different live database, so the restore has something to replace.
        val target = dbDir(uniqueDir("dst1"))
        File(target, "data.sqlite").writeText("current-database")

        val result = DataDirBackup.restore(ByteArrayInputStream(archive.toByteArray()), target)

        assertEquals(DataDirBackup.Result.Restored, result)
        assertEquals("database-bytes", File(target, "data.sqlite").readText())
        assertEquals("wal-bytes", File(target, "data.sqlite-wal").readText())
        assertEquals("shm-bytes", File(target, "data.sqlite-shm").readText())
    }

    @Test
    fun `a restore leaves no stale WAL behind`() {
        val source = dbDir(uniqueDir("src3"))
        val archive = ByteArrayOutputStream()
        DataDirBackup.export(source, archive)

        val target = dbDir(uniqueDir("dst2"))
        // A WAL with content the restored database never wrote. If it survived,
        // SQLite would replay it on top of the restored database.
        File(target, "data.sqlite-wal").writeText("stale-wal")

        DataDirBackup.restore(ByteArrayInputStream(archive.toByteArray()), target)

        assertEquals("wal-bytes", File(target, "data.sqlite-wal").readText())
    }

    @Test
    fun `restoring a file that is not a backup leaves the live database alone`() {
        val target = dbDir(uniqueDir("dst3"))
        val original = File(target, "data.sqlite").readText()

        val result = DataDirBackup.restore(
            ByteArrayInputStream("not a zip archive at all".toByteArray()),
            target,
        )

        // Restoring is destructive, so the failure mode has to be "nothing
        // happened". An operator who picked the wrong file must still have their
        // database.
        assertTrue("expected a failure, got $result", result is DataDirBackup.Result.Failed)
        assertEquals(original, File(target, "data.sqlite").readText())
    }

    @Test
    fun `restoring an empty archive leaves the live database alone`() {
        val target = dbDir(uniqueDir("dst4"))
        val original = File(target, "data.sqlite").readText()
        val empty = ByteArrayOutputStream()
        ZipOutputStream(empty).use { }

        val result = DataDirBackup.restore(ByteArrayInputStream(empty.toByteArray()), target)

        assertTrue("expected a failure, got $result", result is DataDirBackup.Result.Failed)
        assertEquals(original, File(target, "data.sqlite").readText())
    }

    @Test
    fun `an archive entry that tries to escape the database directory is not written`() {
        // A zip entry named "../cli-secret" would otherwise be written outside the
        // database directory. Only the names this class wrote are accepted.
        val outside = uniqueDir("parent")
        outside.mkdirs()
        val target = File(outside, "db")
        target.mkdirs()
        File(target, "data.sqlite").writeText("current")
        File(outside, "cli-secret").writeText("original-secret")

        val malicious = ByteArrayOutputStream()
        ZipOutputStream(malicious).use { zip ->
            zip.putNextEntry(ZipEntry("../cli-secret"))
            zip.write("replaced-secret".toByteArray())
            zip.closeEntry()
            zip.putNextEntry(ZipEntry("data.sqlite"))
            zip.write("restored".toByteArray())
            zip.closeEntry()
        }

        DataDirBackup.restore(ByteArrayInputStream(malicious.toByteArray()), target)

        assertEquals("original-secret", File(outside, "cli-secret").readText())
    }

    @Test
    fun `the suggested backup name is chronological and readable`() {
        val name = DataDirBackup.suggestedName(now = 0L)

        // Sortable by name, and not a bare timestamp the operator cannot read.
        assertTrue("name was $name", name.startsWith("9router-backup-"))
        assertTrue("name was $name", name.endsWith(".zip"))
    }

    @Test
    fun `a restore round-trips a database written by an export`() {
        val source = dbDir(uniqueDir("src4"))
        File(source, "data.sqlite").writeText("operator-database")
        val archive = ByteArrayOutputStream()
        DataDirBackup.export(source, archive)

        val target = File(uniqueDir("round-trip-dst"), "db").apply { mkdirs() }
        target.mkdirs()

        assertEquals(DataDirBackup.Result.Restored, DataDirBackup.restore(ByteArrayInputStream(archive.toByteArray()), target))
        assertEquals("operator-database", File(target, "data.sqlite").readText())
        assertNotNull(ZipInputStream(ByteArrayInputStream(archive.toByteArray())).nextEntry)
    }
}
