package discovery

import (
	"strings"
	"testing"
)

// Found by dogfooding on Python projects: the generated command was
// `flask --app app run`, but the port came from app.run(port=5001), which
// `flask run` ignores, so the probe hit 5001 while Flask listened on 5000.
func TestFlaskCommandCarriesThePortFromAppRun(t *testing.T) {
	got, _ := view(t, map[string]string{
		"requirements.txt": "Flask==3.0\n",
		"app.py":           "from flask import Flask\napp = Flask(__name__)\nif __name__ == '__main__':\n    app.run(port=5001)\n",
	})
	checkCand(t, got, wantCand{name: strings.ToLower(got[0].name), cmd: "flask --app app run --port 5001", port: 5001, fw: "flask"})
	// The default port needs no flag.
	got, _ = view(t, map[string]string{
		"requirements.txt": "Flask==3.0\n",
		"app.py":           "from flask import Flask\napp = Flask(__name__)\n",
	})
	if strings.Contains(got[0].cmd, "--port") || got[0].port != 5000 {
		t.Fatalf("default port: %+v", got[0])
	}
}

func TestAnnotatedAppObjectsAreFound(t *testing.T) {
	got, _ := view(t, map[string]string{
		"requirements.txt": "fastapi\nuvicorn\n",
		"main.py":          "from fastapi import FastAPI\napp: FastAPI = FastAPI()\n",
	})
	if len(got) != 1 || !strings.HasPrefix(got[0].cmd, "uvicorn main:app") {
		t.Fatalf("%+v", got)
	}
}

func TestProcfileProcessesBecomeServices(t *testing.T) {
	got, _ := view(t, map[string]string{
		"Procfile": "# comment\nweb: gunicorn app:app --bind 0.0.0.0:8123\nworker: celery -A tasks worker\nrelease: python migrate.py\n",
	})
	if len(got) != 2 {
		t.Fatalf("want web and worker (release is a deploy hook), got %+v", got)
	}
	checkCand(t, got, wantCand{name: "web", cmd: "gunicorn app:app --bind 0.0.0.0:8123", port: 8123})
	checkCand(t, got, wantCand{name: "worker", cmd: "celery -A tasks worker"})
}

// A Procfile web process and the native project in the same directory are one
// service: the Procfile's command (declared by the project) is primary.
func TestProcfileWebMergesWithTheNativeCandidate(t *testing.T) {
	res := scan(t, tree(t, map[string]string{
		"requirements.txt": "Flask==3.0\n",
		"app.py":           "from flask import Flask\napp = Flask(__name__)\n",
		"Procfile":         "web: gunicorn app:app\nworker: celery -A tasks worker\n",
	}))
	if len(res.Candidates) != 2 {
		t.Fatalf("web must merge into the Flask project, leaving it and worker: %+v", res.Candidates)
	}
	var web, worker bool
	for _, c := range res.Candidates {
		switch {
		case c.Framework == "flask":
			web = true
			if c.Command.Value != "gunicorn app:app" || len(c.Alternatives) != 1 || !strings.HasPrefix(c.Alternatives[0].Value, "flask --app app run") {
				t.Errorf("Procfile command should be primary, flask's the alternative: %+v %+v", c.Command, c.Alternatives)
			}
		case c.Name == "worker":
			worker = true
		}
	}
	if !web || !worker {
		t.Fatalf("web=%v worker=%v", web, worker)
	}
}

// $PORT in a Procfile is set by the platform; under Kestrel nobody sets it.
func TestProcfileWarnsAboutDollarPort(t *testing.T) {
	res := scan(t, tree(t, map[string]string{"Procfile": "web: gunicorn app:app -b 0.0.0.0:$PORT\n"}))
	found := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "$PORT") && strings.Contains(w, "Procfile:1") {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings: %v", res.Warnings)
	}
}

// Found by dogfooding: a Hono app on @hono/node-server had no port, so it got no
// health probe. serve(app) defaults to 3000.
func TestHonoOnNodeGetsTheServerDefaultPort(t *testing.T) {
	got, _ := view(t, map[string]string{
		"package.json": `{"name":"bot","scripts":{"dev":"tsx watch src/index.ts"},"dependencies":{"hono":"^4","@hono/node-server":"^1"}}`,
	})
	if len(got) != 1 || got[0].port != 3000 || got[0].fw != "hono" {
		t.Fatalf("%+v", got)
	}
	// An explicit port in the script still wins.
	got, _ = view(t, map[string]string{
		"package.json": `{"name":"bot","scripts":{"dev":"tsx watch src/index.ts --port 4100"},"dependencies":{"hono":"^4","@hono/node-server":"^1"}}`,
	})
	if got[0].port != 4100 {
		t.Fatalf("the script's port should win: %+v", got)
	}
}

func TestStaticSiteGetsAHintNotAGuess(t *testing.T) {
	res := scan(t, tree(t, map[string]string{"index.html": "<h1>hi</h1>", "style.css": "body{}"}))
	if len(res.Candidates) != 0 {
		t.Fatalf("Kestrel must not invent a server: %+v", res.Candidates)
	}
	found := false
	for _, w := range res.Warnings {
		found = found || strings.Contains(w, "static site")
	}
	if !found {
		t.Fatalf("warnings: %v", res.Warnings)
	}
	// A real service next to an index.html gets no such hint.
	res = scan(t, tree(t, map[string]string{"index.html": "x", "package.json": `{"name":"a","scripts":{"dev":"vite"},"devDependencies":{"vite":"^5"}}`}))
	for _, w := range res.Warnings {
		if strings.Contains(w, "static site") {
			t.Fatalf("unexpected hint: %v", res.Warnings)
		}
	}
}

// Many machines (macOS, current Debian/Ubuntu) have only python3, so a
// generated `python ...` command fails there with "command not found".
func TestPythonCommandsUsePython3(t *testing.T) {
	got, _ := view(t, map[string]string{"manage.py": "# django\n", "requirements.txt": "django\n"})
	if len(got) != 1 || got[0].cmd != "python3 manage.py runserver" {
		t.Fatalf("django: %+v", got)
	}
	got, _ = view(t, map[string]string{"main.py": "print(1)\n", "requirements.txt": "requests\n"})
	if len(got) != 1 || got[0].cmd != "python3 main.py" {
		t.Fatalf("entry file: %+v", got)
	}
}
