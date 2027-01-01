cask: *.go go.mod go.sum
	go build .

.PHONY: test
test: cask
	go test .

.PHONY: coverage
coverage: cask
	go test -coverprofile=coverage.out ./...

.PHONY: coverage-report
coverage-report: coverage
	go tool cover -html=coverage.out

clustertmp:
	mkdir -p /tmp/cask{0,1,2,3,4,5,6}

.PHONY: cluster
cluster: cask clustertmp
	python run_cluster.py

.PHONY: lint
lint:
	golangci-lint run

ANSIBLE_DIR ?= $(HOME)/code/sys/ansible/home

# Deploy a release to thunk with the ansible cask role (only that role
# runs). CI publishes a release for each main commit that passes the tests.
# Deploys the latest release, which must be for the current origin/main;
# VERSION=rNN deploys a particular one.
.PHONY: deploy
deploy:
	@version="$(VERSION)"; \
	if [ -z "$$version" ]; then \
		git fetch -q origin main || exit 1; \
		version=$$(gh release view --json tagName -q .tagName) || exit 1; \
		target=$$(gh release view "$$version" --json targetCommitish -q .targetCommitish) || exit 1; \
		head=$$(git rev-parse origin/main); \
		if [ "$$target" != "$$head" ]; then \
			echo "The latest release, $$version, is for $$target, not origin/main ($$head)."; \
			echo "Its release workflow may still be running. To deploy $$version anyway: make deploy VERSION=$$version"; \
			exit 1; \
		fi; \
	fi; \
	echo "Deploying cask $$version"; \
	$(MAKE) -C $(ANSIBLE_DIR) cask VERSION=$$version
