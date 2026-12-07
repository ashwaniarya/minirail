# Oracle Cloud Always Free Setup for minirail

**Target:** Oracle Cloud Always Free Tier - Ampere A1 (ARM64)
- Up to 4 OCPU / 24 GB RAM (Always Free)
- Ubuntu 22.04 or 24.04 LTS
- **Cost:** $0/month forever (with Always Free limits)

## 📋 Prerequisites

- Valid email address
- Credit/debit card (for verification only, won't be charged)
- SSH key pair (or we'll create one)

## 🔧 Step 1: Sign Up for Oracle Cloud

### 1.1 Create Account

1. Go to https://www.oracle.com/cloud/free/
2. Click **Start for free**
3. Fill in:
   - Country/Region
   - Name and email
   - **Important:** Choose your **Home Region** carefully (cannot be changed later)
     - Recommended: `India South (Hyderabad)` or `India West (Mumbai)`
     - Choose closest to your users
     - A1 capacity varies by region

4. Complete verification:
   - Phone verification
   - Credit card verification (only for identity, $0 charge)

5. Set password and complete setup

**Oracle Free Tier Limits:** https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm

### 1.2 Understanding Always Free

**Always Free Ampere A1 Compute:**
- Up to 4 OCPUs
- Up to 24 GB memory
- 2 VMs with 1 OCPU and 12 GB each OR 1 VM with 4 OCPU and 24 GB
- 200 GB Block Storage
- 10 TB outbound data transfer per month

**Key Points:**
- Resources are free **forever** (as long as Oracle continues the program)
- No automatic charges if you stay within Always Free limits
- Upgrading to Pay As You Go keeps Always Free resources free (but enables paid services)

**Idle Instance Policy:**
- Oracle may reclaim Always Free Compute instances that have been **idle** (see Step 8 for details)
- Block Storage, Object Storage, and other services are not affected by idle policy

**Reference:** https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm#compute__idleinstances

## 🖥️ Step 2: Create A1 Flex VM Instance

### 2.1 Navigate to Compute

1. Log in to Oracle Cloud Console
2. Click ☰ menu → **Compute** → **Instances**
3. Click **Create Instance**

### 2.2 Configure Instance

**Name:** `minirail-prod`

**Placement:** Leave default (Availability Domain will be selected automatically)

**Image and Shape:**

1. Click **Edit** next to Image and Shape
2. **Image:**
   - Click **Change Image**
   - Select **Canonical Ubuntu** (22.04 or 24.04 Minimal)
   - Click **Select Image**

3. **Shape:**
   - Click **Change Shape**
   - Select **Ampere** (ARM-based processor)
   - Select **VM.Standard.A1.Flex**
   - Configure OCPUs: **4** (or start with 2)
   - Memory: **24 GB** (or 12 GB for 2 OCPU)
   - Click **Select Shape**

**⚠️ "Out of Capacity" Error?**

A1 instances are popular and can be out of capacity. If you see this error:

**Workaround:**
- Try different Availability Domains (change in Placement)
- Try different times (early morning or late night in your region)
- Try smaller shape first (1 OCPU / 6 GB), then resize later
- Try different regions (must be in Home Region, consider this during signup)
- Use the trick: Keep clicking "Create" every few seconds/minutes - capacity opens up

**Community tip:** Some users report success by scripting retries or using Oracle Cloud CLI to auto-retry.

### 2.3 Networking

**VCN Information:**
- Leave default (auto-creates VCN) OR select existing VCN
- Subnet: Leave default or create public subnet

**Public IP:**
- ✅ **Assign a public IPv4 address** (required for minirail)

### 2.4 SSH Keys

**Option A: Upload Your Key (Recommended)**
1. If you have `~/.ssh/id_rsa.pub`, paste its contents
2. Or generate new key on your machine:
   ```bash
   ssh-keygen -t rsa -b 4096 -f ~/.ssh/oracle_minirail
   cat ~/.ssh/oracle_minirail.pub  # Copy this
   ```

**Option B: Generate New Key Pair**
1. Click **Generate a key pair for me**
2. Download private key (`.key` file)
3. Save securely - you'll need this to SSH

**Add SSH Keys:** Paste public key in the box

### 2.5 Boot Volume

- Leave default (200 GB available in Always Free)
- Or reduce to 50-100 GB if sufficient

### 2.6 Create Instance

1. Review configuration
2. Click **Create**
3. Wait 2-5 minutes for provisioning
4. Note the **Public IP address** once instance is **Running**

## 🔐 Step 3: Configure VCN Security List

Oracle Cloud has **TWO** firewalls that need configuration:
1. VCN Security List (cloud-level)
2. Instance iptables (OS-level, see Step 4)

### 3.1 Open VCN Security List

1. On your instance page, under **Instance Information**
2. Click **Virtual Cloud Network** name (e.g., `vcn-...`)
3. Under **Resources** (left sidebar), click **Security Lists**
4. Click **Default Security List for vcn-...**

### 3.2 Add Ingress Rules

Click **Add Ingress Rules** for each of these:

**Rule 1: HTTP**
- Stateless: ❌ No
- Source CIDR: `0.0.0.0/0`
- IP Protocol: `TCP`
- Source Port Range: `All`
- Destination Port Range: `80`
- Description: `HTTP for minirail apps`

**Rule 2: HTTPS**
- Stateless: ❌ No
- Source CIDR: `0.0.0.0/0`
- IP Protocol: `TCP`
- Source Port Range: `All`
- Destination Port Range: `443`
- Description: `HTTPS for minirail apps`

**Rule 3: SSH** (should already exist)
- Source CIDR: `0.0.0.0/0`
- Destination Port: `22`
- (Or restrict to your IP: `YOUR_IP/32`)

Click **Add Ingress Rules** after each one.

**Verification:** You should now see rules for ports 22, 80, and 443.

## 🔥 Step 4: Fix Ubuntu iptables (Critical!)

Oracle's Ubuntu images have **iptables rules that block ports 80 and 443** even after you open them in the Security List. You **must** fix this.

### 4.1 SSH to Instance

```bash
# If you generated key with Oracle
chmod 600 ~/Downloads/ssh-key-*.key
ssh -i ~/Downloads/ssh-key-*.key ubuntu@YOUR_PUBLIC_IP

# If you used your own key
ssh -i ~/.ssh/oracle_minirail ubuntu@YOUR_PUBLIC_IP
```

### 4.2 Check Current iptables Rules

```bash
sudo iptables -L INPUT -v -n --line-numbers
```

You'll likely see `REJECT` rules for many ports.

### 4.3 Open Ports 80 and 443

Run these commands **exactly** as shown:

```bash
# Allow HTTP
sudo iptables -I INPUT 1 -p tcp --dport 80 -j ACCEPT

# Allow HTTPS
sudo iptables -I INPUT 1 -p tcp --dport 443 -j ACCEPT

# Verify rules are added
sudo iptables -L INPUT -v -n --line-numbers
```

You should see ACCEPT rules for ports 80 and 443 at the top.

### 4.4 Make iptables Rules Persistent

**Ubuntu 22.04/24.04:**

```bash
# Install iptables-persistent
sudo apt-get update
sudo apt-get install -y iptables-persistent

# Save current rules
sudo netfilter-persistent save

# Verify persistence
sudo netfilter-persistent reload
sudo iptables -L INPUT -v -n --line-numbers
```

**Alternative: Use cloud-init** (see Step 6 for automated setup)

### 4.5 Test Connectivity

From your local machine:

```bash
# Test if port 80 is reachable
nc -zv YOUR_PUBLIC_IP 80

# Should output: Connection to YOUR_PUBLIC_IP 80 port [tcp/http] succeeded!
```

If this fails, double-check VCN Security List and iptables rules.

## 🌐 Step 5: Configure DNS

Point your domain to the Oracle instance:

```bash
# A records
apps.yourdomain.com         A    YOUR_PUBLIC_IP
*.apps.yourdomain.com       A    YOUR_PUBLIC_IP
console.apps.yourdomain.com A    YOUR_PUBLIC_IP
```

**Verify DNS propagation:**
```bash
dig +short apps.yourdomain.com
# Should return: YOUR_PUBLIC_IP
```

## 🚀 Step 6: Install minirail

### Option A: Automated Install (cloud-init)

If creating a **new instance**, use the cloud-init script:

1. During instance creation, click **Show Advanced Options**
2. Paste contents of `scripts/oracle-cloud-init.yaml`
3. Create instance
4. Wait 5-10 minutes for cloud-init to complete
5. Check logs: `sudo cat /var/log/cloud-init-output.log`

### Option B: Manual Install (Existing Instance)

SSH to your instance and run:

```bash
# Download and run bootstrap
curl -fsSL https://raw.githubusercontent.com/ashwaniarya/minirail/main/bootstrap/vps-setup.sh -o /tmp/setup.sh
chmod +x /tmp/setup.sh
sudo /tmp/setup.sh
```

This installs:
- Docker Engine
- Caddy
- PostgreSQL container
- UFW firewall
- fail2ban
- Creates `minirail` user

### 6.1 Deploy minirail Binary

On your development machine:

```bash
# Build for ARM64
GOOS=linux GOARCH=arm64 go build -o minirail ./cmd/minirail

# Copy to Oracle instance
scp -i ~/.ssh/oracle_minirail minirail ubuntu@YOUR_PUBLIC_IP:/tmp/

# On the instance
sudo mv /tmp/minirail /opt/minirail/bin/
sudo chmod +x /opt/minirail/bin/minirail
sudo chown minirail:minirail /opt/minirail/bin/minirail
```

### 6.2 Configure Environment

```bash
# Create .env file
sudo cat > /opt/minirail/.env <<EOF
DOMAIN=apps.yourdomain.com
ADMIN_PASSWORD=$(openssl rand -base64 32)
WEBHOOK_SECRET=$(openssl rand -base64 32)
GITHUB_TOKEN=
PG_ADMIN_URL=$(sudo cat /opt/minirail/postgres-password.txt | xargs -I {} echo "postgresql://postgres:{}@localhost:5432/postgres")
REGISTRY=localhost:5000
DATA_DIR=/opt/minirail/data
CADDY_ADMIN_URL=http://localhost:2019
ADDR=:8080
SCHEME=https
EOF

# Secure it
sudo chmod 600 /opt/minirail/.env
sudo chown minirail:minirail /opt/minirail/.env
```

### 6.3 Install systemd Service

```bash
# Copy service file
sudo curl -fsSL https://raw.githubusercontent.com/ashwaniarya/minirail/main/bootstrap/minirail.service \
  -o /etc/systemd/system/minirail.service

# Start service
sudo systemctl daemon-reload
sudo systemctl enable minirail
sudo systemctl start minirail

# Check status
sudo systemctl status minirail
```

### 6.4 Verify Installation

```bash
# Check minirail logs
sudo journalctl -u minirail -f

# Check Caddy
curl http://localhost:2019/config/

# Access dashboard
# Open: https://console.apps.yourdomain.com
# User: admin
# Password: (from /opt/minirail/.env)
```

## 🔄 Step 7: Setup Backups

```bash
# Install backup cron job
sudo crontab -e -u minirail

# Add this line:
0 2 * * * /opt/minirail/bin/backup.sh
```

**Optional:** Configure S3 backup (Oracle Object Storage is free!)

```bash
# In /opt/minirail/.env, add:
REMOTE_BACKUP_ENABLED=true
S3_BUCKET=minirail-backups
AWS_ACCESS_KEY_ID=your_oracle_access_key
AWS_SECRET_ACCESS_KEY=your_oracle_secret
```

**Oracle Object Storage (Always Free):** 20 GB storage
- https://docs.oracle.com/en-us/iaas/Content/Object/Concepts/objectstorageoverview.htm

## ⚠️ Step 8: Avoid Idle Instance Reclamation

**Oracle's Idle Instance Policy:**

From Oracle docs:
> "Idle Always Free compute instances may be reclaimed by Oracle. Oracle will deem virtual machine and bare metal compute instances as idle if, during a 7-day period, the following are true:
> - CPU utilization for the 95th percentile is less than 15%
> - Network utilization is less than 15%
> - Memory utilization is less than 15% (applies to A1 shapes only)"

**Reference:** https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm#compute__idleinstances

**To Avoid Reclamation:**

1. **Normal Usage:** Running minirail with apps should keep instance active
2. **Monitor Usage:** Check Oracle Console → Instance → Metrics
3. **Upgrade to Pay As You Go (Optional):**
   - Keeps Always Free resources free forever (no charges for Always Free tier)
   - Removes idle reclamation risk
   - Enables access to paid services if needed
   - **Reference:** https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Upgrading_to_a_Paid_Account.htm
   - Quote: *"Your Always Free resources will continue to be available at no charge"*

4. **Idle Protection (if truly idle):**
   - Add a cron job to generate minimal activity
   - Or deploy a simple "keepalive" app

**Recommendation:** For production minirail, normal usage should prevent idle reclamation. Monitor metrics in first 2 weeks.

## 🎉 Step 9: Deploy Your First App

1. Access dashboard: `https://console.apps.yourdomain.com`
2. Click **New App**
3. Fill in:
   - Name: `hello`
   - Repo: `https://github.com/yourusername/your-app`
   - Branch: `main`
   - Type: `web`
4. Click **Create**
5. Click **Deploy**
6. Wait for build to complete
7. Access: `https://hello.apps.yourdomain.com`

## 📊 Monitoring & Maintenance

```bash
# Service status
sudo systemctl status minirail

# Logs
sudo journalctl -u minirail -f

# Docker containers
docker ps

# Disk usage
df -h

# Memory usage
free -h

# Check for updates
sudo apt update && sudo apt list --upgradable
```

## 🆘 Troubleshooting

### Can't SSH to instance
- Check Security List has port 22 open
- Check iptables: `sudo iptables -L INPUT -n`
- Verify SSH key is correct
- Try SSH with verbose: `ssh -v -i key.pem ubuntu@IP`

### Can't access apps (ports 80/443)
- Verify VCN Security List rules (see Step 3)
- Fix iptables (see Step 4)
- Test: `nc -zv YOUR_IP 80`
- Check Caddy: `curl http://localhost:2019/config/`

### Build fails "wrong architecture"
- Must build with `GOARCH=arm64` on dev machine
- Or build directly on Oracle instance

### Out of capacity for A1
- Try different Availability Domain
- Try different time of day
- Try smaller shape (1-2 OCPU first)
- Keep retrying - capacity opens up

### Instance reclaimed by Oracle
- Check if usage was truly idle
- Consider upgrading to Pay As You Go (keeps Always Free tier)
- Contact Oracle Support

## 📚 Useful Links

- **Oracle Cloud Free Tier:** https://www.oracle.com/cloud/free/
- **Always Free Resources:** https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm
- **A1 Compute:** https://docs.oracle.com/en-us/iaas/Content/Compute/References/arm.htm
- **Idle Instance Policy:** https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm#compute__idleinstances
- **Upgrading to Paid:** https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Upgrading_to_a_Paid_Account.htm
- **VCN Security Lists:** https://docs.oracle.com/en-us/iaas/Content/Network/Concepts/securitylists.htm
- **Oracle Ubuntu Images:** https://docs.oracle.com/en-us/iaas/images/

---

**Cost Summary:** $0/month (within Always Free limits, forever)
