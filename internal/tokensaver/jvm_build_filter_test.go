package tokensaver

import (
	"strings"
	"testing"
)

// Real `javac -verbose` output captured on this host (host paths sanitized to
// /app; only the dropped verbose annotation lines carried them).
const javacVerboseFixture = "[parsing started SimpleFileObject[/app/com/example/Foo.java]]\n" +
	"[parsing completed 19ms]\n" +
	"[parsing started SimpleFileObject[/app/com/example/Bar.java]]\n" +
	"[parsing completed 2ms]\n" +
	"[loading /modules/java.base/module-info.class]\n" +
	"[loading /modules/jdk.management.agent/module-info.class]\n" +
	"[loading /modules/java.smartcardio/module-info.class]\n" +
	"[loading /modules/jdk.dynalink/module-info.class]\n" +
	"[loading /modules/jdk.compiler/module-info.class]\n" +
	"[loading /modules/jdk.jstatd/module-info.class]\n" +
	"[loading /modules/java.datatransfer/module-info.class]\n" +
	"[loading /modules/java.logging/module-info.class]\n" +
	"[loading /modules/jdk.incubator.vector/module-info.class]\n" +
	"[loading /modules/java.se/module-info.class]\n" +
	"[loading /modules/jdk.zipfs/module-info.class]\n" +
	"[loading /modules/java.net.http/module-info.class]\n" +
	"[loading /modules/jdk.internal.vm.compiler.management/module-info.class]\n" +
	"[loading /modules/jdk.jdeps/module-info.class]\n" +
	"[loading /modules/jdk.editpad/module-info.class]\n" +
	"[loading /modules/jdk.xml.dom/module-info.class]\n" +
	"[loading /modules/jdk.javadoc/module-info.class]\n" +
	"[loading /modules/java.naming/module-info.class]\n" +
	"[loading /modules/jdk.httpserver/module-info.class]\n" +
	"[loading /modules/java.rmi/module-info.class]\n" +
	"[loading /modules/jdk.internal.le/module-info.class]\n" +
	"[loading /modules/java.prefs/module-info.class]\n" +
	"[loading /modules/jdk.accessibility/module-info.class]\n" +
	"[loading /modules/jdk.unsupported/module-info.class]\n" +
	"[loading /modules/java.xml.crypto/module-info.class]\n" +
	"[loading /modules/jdk.jlink/module-info.class]\n" +
	"[loading /modules/java.sql/module-info.class]\n" +
	"[loading /modules/jdk.internal.vm.ci/module-info.class]\n" +
	"[loading /modules/jdk.localedata/module-info.class]\n" +
	"[loading /modules/jdk.jartool/module-info.class]\n" +
	"[loading /modules/jdk.internal.vm.compiler/module-info.class]\n" +
	"[loading /modules/jdk.internal.opt/module-info.class]\n" +
	"[loading /modules/jdk.sctp/module-info.class]\n" +
	"[loading /modules/java.management/module-info.class]\n" +
	"[loading /modules/jdk.internal.ed/module-info.class]\n" +
	"[loading /modules/java.compiler/module-info.class]\n" +
	"[loading /modules/jdk.naming.rmi/module-info.class]\n" +
	"[loading /modules/jdk.attach/module-info.class]\n" +
	"[loading /modules/jdk.crypto.ec/module-info.class]\n" +
	"[loading /modules/java.desktop/module-info.class]\n" +
	"[loading /modules/jdk.nio.mapmode/module-info.class]\n" +
	"[loading /modules/java.security.sasl/module-info.class]\n" +
	"[loading /modules/java.xml/module-info.class]\n" +
	"[loading /modules/jdk.crypto.cryptoki/module-info.class]\n" +
	"[loading /modules/jdk.jconsole/module-info.class]\n" +
	"[loading /modules/java.scripting/module-info.class]\n" +
	"[loading /modules/jdk.jsobject/module-info.class]\n" +
	"[loading /modules/java.security.jgss/module-info.class]\n" +
	"[loading /modules/jdk.security.jgss/module-info.class]\n" +
	"[loading /modules/jdk.jdwp.agent/module-info.class]\n" +
	"[loading /modules/jdk.jdi/module-info.class]\n" +
	"[loading /modules/jdk.jshell/module-info.class]\n" +
	"[loading /modules/jdk.charsets/module-info.class]\n" +
	"[loading /modules/jdk.unsupported.desktop/module-info.class]\n" +
	"[loading /modules/jdk.management/module-info.class]\n" +
	"[loading /modules/jdk.jfr/module-info.class]\n" +
	"[loading /modules/jdk.internal.jvmstat/module-info.class]\n" +
	"[loading /modules/jdk.jpackage/module-info.class]\n" +
	"[loading /modules/java.instrument/module-info.class]\n" +
	"[loading /modules/java.management.rmi/module-info.class]\n" +
	"[loading /modules/java.transaction.xa/module-info.class]\n" +
	"[loading /modules/jdk.naming.dns/module-info.class]\n" +
	"[loading /modules/jdk.hotspot.agent/module-info.class]\n" +
	"[loading /modules/jdk.jcmd/module-info.class]\n" +
	"[loading /modules/jdk.security.auth/module-info.class]\n" +
	"[loading /modules/java.sql.rowset/module-info.class]\n" +
	"[loading /modules/jdk.management.jfr/module-info.class]\n" +
	"[loading /modules/jdk.net/module-info.class]\n" +
	"[loading /modules/jdk.random/module-info.class]\n" +
	"[search path for source files: .]\n" +
	"[search path for class files: /usr/lib/jvm/java-21-openjdk/lib/modules,.]\n" +
	"[loading /modules/java.base/java/lang/Object.class]\n" +
	"[loading /modules/java.base/java/lang/Deprecated.class]\n" +
	"[loading /modules/java.base/java/lang/annotation/Retention.class]\n" +
	"[loading /modules/java.base/java/lang/annotation/RetentionPolicy.class]\n" +
	"[loading /modules/java.base/java/lang/annotation/Target.class]\n" +
	"[loading /modules/java.base/java/lang/annotation/ElementType.class]\n" +
	"[checking com.example.Foo]\n" +
	"[loading /modules/java.base/java/io/Serializable.class]\n" +
	"[loading /modules/java.base/java/lang/AutoCloseable.class]\n" +
	"com/example/Foo.java:4: error: cannot find symbol\n" +
	"        int c = missing + a + b;\n" +
	"                ^\n" +
	"  symbol:   variable missing\n" +
	"  location: class Foo\n" +
	"[checking com.example.Bar]\n" +
	"[loading /modules/java.base/java/lang/Thread.class]\n" +
	"[loading /modules/java.base/java/lang/Runnable.class]\n" +
	"com/example/Bar.java:6: warning: [removal] stop() in Thread has been deprecated and marked for removal\n" +
	"        t.stop();\n" +
	"         ^\n" +
	"[total 328ms]\n" +
	"1 error\n" +
	"1 warning\n"

// Real javac diagnostics for the same broken sources, unprefixed.
func TestJvmBuildFilterJavacKeepsErrorPayload(t *testing.T) {
	got := rtkToolResult(t, "javac -d /app/out com/example/Foo.java", javacVerboseFixture)

	for _, want := range []string{
		"com/example/Foo.java:4: error: cannot find symbol",
		"        int c = missing + a + b;",
		"                ^",
		"  symbol:   variable missing",
		"  location: class Foo",
		"com/example/Bar.java:6: warning: [removal] stop() in Thread has been deprecated and marked for removal",
		"        t.stop();",
		"         ^",
		"1 error",
		"1 warning",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("diagnostic line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{"[loading ", "[parsing started", "[checking ", "[total 328ms]"} {
		if strings.Contains(got, noise) {
			t.Fatalf("verbose noise survived: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(javacVerboseFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(javacVerboseFixture), rtkBodyLineCount(got))
	}
}

// Maven build output modeled on the documented format (no JDK/maven install on
// the capture host): [ERROR] diagnostics stay byte-identical while banner and
// progress noise goes.
func TestJvmBuildFilterMavenKeepsErrorPayload(t *testing.T) {
	in := "[INFO] Scanning for projects...\n" +
		"[INFO] \n" +
		"[INFO] ---------------< com.example:app >----------------\n" +
		"[INFO] Building app 1.0-SNAPSHOT\n" +
		"[INFO] --------------------------------[ jar ]---------------------------------\n" +
		"[INFO] \n" +
		"[INFO] --- maven-compiler-plugin:3.11.0:compile (default-compile) @ app ---\n" +
		"[INFO] Compiling 3 source files with javac [debug parameters release 17] to /app/target/classes\n" +
		"[INFO] Downloading from central: https://repo.maven.apache.org/maven2/org/example/dep/1.0/dep-1.0.pom\n" +
		"[INFO] Downloaded from central: https://repo.maven.apache.org/maven2/org/example/dep/1.0/dep-1.0.pom (2.1 kB at 1.2 MB/s)\n" +
		"[ERROR] /app/src/main/java/com/example/Foo.java:[12,5] cannot find symbol\n" +
		"[ERROR]   symbol:   method foo()\n" +
		"[ERROR]   location: class com.example.Bar\n" +
		"[ERROR] Failed to execute goal org.apache.maven.plugins:maven-compiler-plugin:3.11.0:compile (default-compile) on project app: Compilation failure\n" +
		"[ERROR] -> [Help 1]\n" +
		"[ERROR] \n" +
		"[ERROR] For more information about the errors and possible solutions, please read the following articles:\n" +
		"[ERROR] http://cwiki.apache.org/confluence/display/MAVEN/MojoFailureException\n" +
		"[INFO] BUILD FAILURE\n" +
		"[INFO] ------------------------------------------------------------------------\n" +
		"[INFO] Total time:  1.234 s\n" +
		"[INFO] Finished at: 2026-12-15T05:00:00Z\n" +
		"[INFO] ------------------------------------------------------------------------\n"
	got := rtkToolResult(t, "mvn compile", in)
	for _, want := range []string{
		"[ERROR] /app/src/main/java/com/example/Foo.java:[12,5] cannot find symbol",
		"[ERROR]   symbol:   method foo()",
		"[ERROR]   location: class com.example.Bar",
		"[ERROR] Failed to execute goal org.apache.maven.plugins:maven-compiler-plugin:3.11.0:compile (default-compile) on project app: Compilation failure",
		"[INFO] BUILD FAILURE",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("maven error payload line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{"Scanning for projects", "--- maven-compiler-plugin", "Downloading from", "---------------"} {
		if strings.Contains(got, noise) {
			t.Fatalf("maven noise survived: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(in) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(in), rtkBodyLineCount(got))
	}
}

// A maven success build keeps its build status line.
func TestJvmBuildFilterMavenSuccessKeepsBuildStatus(t *testing.T) {
	in := "[INFO] Scanning for projects...\n" +
		"[INFO] ---------------< com.example:app >----------------\n" +
		"[INFO] Building app 1.0-SNAPSHOT\n" +
		"[INFO] --------------------------------[ jar ]---------------------------------\n" +
		"[INFO] --- maven-compiler-plugin:3.11.0:compile (default-compile) @ app ---\n" +
		"[INFO] Compiling 3 source files with javac [debug parameters release 17] to /app/target/classes\n" +
		"[INFO] Nothing to compile - all classes are freshly compiled\n" +
		"[INFO] BUILD SUCCESS\n" +
		"[INFO] ------------------------------------------------------------------------\n" +
		"[INFO] Total time:  2.345 s\n" +
		"[INFO] Finished at: 2026-12-15T05:00:00Z\n"
	got := rtkToolResult(t, "mvn package", in)
	for _, want := range []string{"[INFO] BUILD SUCCESS", "[INFO] Total time:  2.345 s"} {
		if !strings.Contains(got, want) {
			t.Fatalf("build status line was dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{"Scanning for projects", "--- maven-compiler-plugin", "Nothing to compile"} {
		if strings.Contains(got, noise) {
			t.Fatalf("maven noise survived: %q\ngot:\n%s", noise, got)
		}
	}
}

// JVM program output under `java -cp` is not a build: never filtered.
func TestJvmBuildFilterNoOpOnJavaProgramOutput(t *testing.T) {
	in := "server ready on :8443\n"
	for i := range 12 {
		in += "handled request " + itoa(i) + " ok\n"
	}
	got := rtkToolResult(t, "java -cp /app/out com.example.Main", in)
	if got != in {
		t.Fatalf("program output was rewritten.\ninput:\n%s\noutput:\n%s", in, got)
	}
}
