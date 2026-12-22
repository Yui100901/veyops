// Only used with a fresh, temporary JENKINS_HOME on the loopback interface.
import groovy.json.JsonOutput
import hudson.model.*
import hudson.security.*
import hudson.tasks.Shell
import jenkins.model.Jenkins
import java.util.concurrent.TimeUnit

def j = Jenkins.get()
j.setSecurityRealm(new HudsonPrivateSecurityRealm(false))
def policy = new FullControlOnceLoggedInAuthorizationStrategy()
policy.setAllowAnonymousRead(false)
j.setAuthorizationStrategy(policy)
j.getUpdateCenter().getSites().clear()
j.save()

def report = { name, data ->
    def tmp = new File(j.rootDir, name + ".tmp")
    tmp.text = JsonOutput.toJson(data)
    tmp.renameTo(new File(j.rootDir, name + ".json"))
}
Thread.startDaemon("migration-samples") {
    def scope = ACL.as2(ACL.SYSTEM2)
    def results = [:]
    def stage = "results"
    try {
        ["site-check", "catalog-package"].each { name ->
            def job = j.createProject(FreeStyleProject.class, name)
            def actions = []
            def command = '''#!/bin/sh
set -eu
if [ ! -d .git ]; then git clone -q "$SAMPLE_BASE/$JOB_NAME.git" .; fi
git checkout -q --detach "$SAMPLE_COMMIT"
git rev-parse HEAD > commit.txt
test "$(cat commit.txt)" = "$SAMPLE_COMMIT"
python3 -I build.py
'''
            def pin = System.getenv(name == "site-check" ? "SITE_PIN" : "CATALOG_PIN")
            def output = name == "site-check" ? "out/index.html" : "out/catalog.json"
            if (name == "catalog-package") {
                job.addProperty(new ParametersDefinitionProperty([
                    new ChoiceParameterDefinition("FLAVOR", ["basic","canary"] as String[], "build variant"),
                    new BooleanParameterDefinition("VERBOSE", false, "include details")
                ]))
                actions << new ParametersAction([
                    new StringParameterValue("FLAVOR", "canary"),
                    new BooleanParameterValue("VERBOSE", true)
                ])
                command += '''python3 -I - <<'PY'
import json, os, pathlib, urllib.request
url = os.environ["SAMPLE_TARGET"]
payload = pathlib.Path("out/catalog.json").read_bytes()
with urllib.request.urlopen(urllib.request.Request(url, data=payload, method="PUT"), timeout=10) as response:
    assert response.status == 201
with urllib.request.urlopen(url, timeout=10) as response:
    data = json.load(response)
assert data["flavor"] == "canary" and "preview" in data["items"] and data["verbose"] is True
print("catalog-ready PASS")
PY
'''
            }
            command = command.replace('$SAMPLE_COMMIT', pin)
            job.getBuildersList().add(new Shell(command))
            job.save()
            def build = job.scheduleBuild2(0, new Cause.UserIdCause(), *actions).get(2, TimeUnit.MINUTES)
            if (build.getResult() != Result.SUCCESS) {
                throw new IOException(name + ": " + build.getLog(12).join(" "))
            }
            def workspace = build.getWorkspace()
            results[name] = [commit:workspace.child("commit.txt").readToString().trim(),
                             payload:workspace.child(output).readToString(), ms:build.getDuration()]
            job.makeDisabled(true)
            if (job.isBuilding() || job.isInQueue() || job.scheduleBuild2(0, new Cause.UserIdCause(), *actions) != null) {
                throw new IOException("Old job still active")
            }
            if (name == "catalog-package") {
                report(stage, results)
                stage = "restored"
                while (!new File(j.rootDir, "resume").exists()) {
                    Thread.sleep(100)
                }
                job.makeDisabled(false)
                def restored = job.scheduleBuild2(0, new Cause.UserIdCause(), *actions).get(2, TimeUnit.MINUTES)
                if (restored.getResult() != Result.SUCCESS || restored.number != 2 ||
                    job.getBuildByNumber(1).getResult() != Result.SUCCESS) {
                    throw new IOException("Could not resume with original history")
                }
                results = [restored:true]
            }
        }
    } catch (Throwable e) {
        results.error = e.toString()
    } finally {
        scope.close()
        report(stage, results)
    }
}
