# Hosted bot

One gateway serves the generated website and the authenticated API. One
Clerk user owns one EC2 instance. The browser sends the key over HTTPS to
the gateway, which forwards it on SSH stdin over AWS Systems Manager.
The worker stores it in the harness's root-only credentials directory.
Chat writes owner messages through the root-controlled inbox path and
shows owner messages and final answers from the latest 40 runs.
Each run starts with the harness's usual context. The browser transcript
is not replayed to the provider.

## Clerk

Use a separate development instance first. Enable personal accounts,
email codes and any desired social sign-ins. Enable Clerk Billing for
users, connect the payment processor and publish one recurring hosting
plan without trials. Set the price and currency there. Use the paid
plan ID, distinct from the free plan. Checkout runs in the pricing table.
Users manage subscriptions through their account menu. A canceled item
retains access through its paid period. Past-due or expired items lose
access. The gateway checks the subscription on each request and scans
bindings every five minutes to stop unpaid instances. On resubscription
the next visit starts the same VM. A billing outage blocks API access
and postpones suspension.

## AWS image and launch template

Use an isolated AWS account or VPC for tenants. Build an **empty** Ubuntu
AMI from a clean checkout at the intended commit. Install Go from go.mod,
Git, ACL tools, cron, iptables, OpenSSH server and the SSM agent. Use
a dedicated gateway SSH key. On the disposable builder only, as root,
run `sh website/cloud/image.sh /absolute/path/to/gateway.pub`. It changes
SSH access to a restricted worker command. Keep the private key on the
gateway. Verify sshd configuration, clean image-specific machine IDs,
SSH host keys and cloud-init state for regeneration on launch, and remove
build credentials before capture. Do not clone a live agent.

Set the launch template default to one appropriately sized instance with
that image, encrypted EBS, no inbound rules or public IP, IMDSv2 required,
IPv6 metadata disabled and an SSM-only instance profile. Provide outbound
access to SSM and provider APIs. Block tenant access to internal networks,
other tenants and management services at the network boundary. Keep the
metadata firewall active across boot and firewall reloads. Test metadata
denial as an unprivileged user before accepting customers.

## Gateway

From website/, run `go run . -out /srv/bot/site` and
`go build -o /srv/bot/cloud ./cloud`. Run the binary as a dedicated
unprivileged user with OpenSSH, AWS CLI v2, the Session Manager plugin,
the gateway SSH identity and an AWS region. Limit the gateway role to
launching the selected template, passing only the worker role, describing
instances, starting/stopping tenant instances and opening and closing
SSM SSH sessions for them. Enforce instance quotas, egress limits and
cost alarms. Use one gateway process with persistent, backed-up local
storage. Losing bindings can strand billable resources.

Supply the following through the service manager.

- ORIGIN is the exact HTTPS origin without a trailing slash.
- CLERK_PUBLISHABLE_KEY, CLERK_SECRET_KEY and CLERK_JWT_KEY (multiline
  PEM public key) belong to the same instance. Update the PEM on rotation.
- CLERK_PLAN_ID is the paid plan ID.
- LAUNCH_TEMPLATE_ID is the EC2 template ID.
- SITE_DIR is /srv/bot/site. STATE_DIR is a separate private absolute
  directory, mode 0700, for account bindings and SSH known hosts.

Proxy HTTPS to 127.0.0.1:8080, preserve Origin, rate-limit requests,
disable request body logging and caching, and allow 50 seconds for API
calls. Do not expose the worker or the state directory over HTTP.

Before launch, test two accounts in Clerk test mode, payment, VM isolation,
key rotation, chat, cancellation, suspension and resumption. The initial
provider is fixed per machine. Keys are checked for format at setup and
provider errors surface during use. Stopped disks retain keys, journals
and files and still incur charges. Set and disclose a retention policy,
and arrange operator cleanup of deleted accounts and orphaned resources
before production. This version does not automatically destroy disks.
