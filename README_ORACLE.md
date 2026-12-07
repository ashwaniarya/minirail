# minirail on Oracle Cloud Always Free (ARM64)

**Cost:** $0/month forever (Always Free tier)  
**Hardware:** Ampere A1 Flex - up to 4 OCPU / 24 GB RAM  
**Architecture:** ARM64 (aarch64)

## 🎯 Why Oracle Cloud Always Free?

| Feature | Oracle Always Free | OVH VPS-2 |
|---------|-------------------|-----------|
| **Cost** | $0/month | ~$11/month |
| **CPU** | 4 ARM cores | 4 vCores (x86) |
| **RAM** | 24 GB | 8 GB |
| **Storage** | 200 GB | 75 GB |
| **Bandwidth** | 10 TB/month | Usually metered |
| **Forever** | ✅ Yes (Always Free) | ❌ Paid |

**Catch:** Always Free instances may be reclaimed if idle (CPU/Network/Memory < 15% for 7 days). Normal minirail usage prevents this.

## 🚀 Quick Start

### Step 1: Create Oracle Cloud Account
1. Go to https://www.oracle.com/cloud/free/
2. Sign up (requires card for verification, $0 charge)
3. **Choose home region carefully** (e.g., Mumbai/Hyderabad) - cannot change later

**Full guide:** [`docs/oracle-free-tier.md`](docs/oracle-free-tier.md)

### Step 2: Create A1 Flex Instance
1. Create VM with **Ampere A1 Flex** shape
2. Choose **Ubuntu 22.04 or 24.04**
3. Configure: 4 OCPU / 24 GB RAM (or start with 2/12)
4. Add SSH key
5. Note public IP

**⚠️ Out of Capacity?** A1 is popular. Try different times or Availability Domains. See [troubleshooting guide](docs/oracle-free-tier.md#22-configure-instance).

### Step 3: Configure Networking
1. **VCN Security List:** Open ports 22, 80, 443
2. **iptables (Critical!):** Oracle Ubuntu blocks 80/443 by default

```bash
ssh ubuntu@YOUR_IP

# Open ports in iptables
sudo iptables -I INPUT 1 -p tcp --dport 80 -j ACCEPT
sudo iptables -I INPUT 1 -p tcp --dport 443 -j ACCEPT

# Persist rules
sudo apt-get install -y iptables-persistent
sudo netfilter-persistent save
```

**Detailed instructions:** [`docs/oracle-free-tier.md#step-4-fix-ubuntu-iptables-critical`](docs/oracle-free-tier.md#-step-4-fix-ubuntu-iptables-critical)

### Step 4: Deploy minirail

**Option A: Automated (cloud-init)**

When creating the instance:
1. Click **Show Advanced Options** → **Paste cloud-init script**
2. Paste contents of [`scripts/oracle-cloud-init.yaml`](scripts/oracle-cloud-init.yaml)
3. Create instance and wait 5-10 minutes

**Option B: Manual**

```bash
# On your dev machine: build for ARM64
GOOS=linux GOARCH=arm64 go build -o minirail ./cmd/minirail

# On Oracle instance: run bootstrap
curl -fsSL https://raw.githubusercontent.com/ashwaniarya/minirail/main/bootstrap/vps-setup.sh | sudo bash

# Copy binary
scp minirail ubuntu@YOUR_IP:/tmp/
ssh ubuntu@YOUR_IP "sudo mv /tmp/minirail /opt/minirail/bin/ && sudo chmod +x /opt/minirail/bin/minirail"

# Configure and start (see docs/oracle-free-tier.md Step 6)
```

### Step 5: Configure DNS
Point your domain A records to Oracle instance IP:
```
apps.yourdomain.com         → YOUR_ORACLE_IP
*.apps.yourdomain.com       → YOUR_ORACLE_IP
console.apps.yourdomain.com → YOUR_ORACLE_IP
```

### Step 6: Access Dashboard
```
https://console.apps.yourdomain.com
User: admin
Password: (in /opt/minirail/.env on instance)
```

## 🛡️ Avoiding Idle Reclamation

**Oracle's Policy:**
> "Idle Always Free compute instances may be reclaimed by Oracle. Oracle will deem instances as idle if, during a 7-day period: CPU < 15%, Network < 15%, Memory < 15%."

**Reference:** https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm#compute__idleinstances

**To Avoid:**
1. **Normal usage:** Running minirail with apps keeps instance active
2. **Monitor:** Check Oracle Console → Instance → Metrics
3. **Upgrade to Pay As You Go (Optional):**
   - Keeps Always Free resources free forever
   - Quote from Oracle docs: *"Your Always Free resources will continue to be available at no charge"*
   - Reference: https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Upgrading_to_a_Paid_Account.htm

**Recommendation:** Monitor metrics for first 2 weeks. Normal minirail usage should prevent reclamation.

## 🔧 Architecture Notes

### ARM64 Compatibility
All components are ARM64-native:
- ✅ **Caddy:** ARM64 binaries available
- ✅ **PostgreSQL:** `postgres:17-alpine` supports linux/arm64
- ✅ **Docker images:** Alpine base images are multi-arch
- ✅ **minirail:** Go builds natively for ARM64

### Build Commands
```bash
# Local development (x86_64)
go build ./cmd/minirail

# For Oracle Cloud (ARM64)
GOOS=linux GOARCH=arm64 go build -o minirail ./cmd/minirail
```

### Docker Platform
Bootstrap script automatically detects architecture and pulls correct images:
```bash
docker pull --platform linux/arm64 postgres:17-alpine
```

## 📊 Resource Usage

**Typical minirail + 3 apps:**
- CPU: ~15-25% (well above 15% idle threshold)
- RAM: ~2-4 GB (plenty of headroom with 24 GB)
- Network: Active (apps serving traffic)

**Oracle Metrics:** Monitor in Console → Instances → Metrics

## 🆚 Oracle vs Other VPS Providers

| Provider | Cost/Month | CPU | RAM | Storage | Architecture |
|----------|-----------|-----|-----|---------|--------------|
| **Oracle Free** | **$0** | 4 ARM | 24 GB | 200 GB | ARM64 |
| OVH VPS-2 | $11 | 4 vCore | 8 GB | 75 GB | x86_64 |
| DigitalOcean | $24 | 2 vCore | 4 GB | 80 GB | x86_64 |
| Hetzner CX21 | €5.4 | 2 vCore | 4 GB | 40 GB | x86_64 |

**Winner:** Oracle for personal/low-budget projects. OVH/others for guaranteed availability.

## 📚 Documentation

- **[Complete Oracle Setup Guide](docs/oracle-free-tier.md)** - Step-by-step for beginners
- **[Cloud-init Script](scripts/oracle-cloud-init.yaml)** - Automated setup
- **[VPS Bootstrap](bootstrap/vps-setup.sh)** - ARM64-aware setup script

## 🆘 Troubleshooting

### Can't create A1 instance (Out of Capacity)
- Try different times (early morning, late night)
- Try different Availability Domains
- Try smaller shape first (1-2 OCPU), resize later
- Keep retrying - capacity opens up

### Apps not accessible (ports 80/443)
1. Check VCN Security List (Oracle Console)
2. **Fix iptables** (most common issue):
   ```bash
   sudo iptables -I INPUT 1 -p tcp --dport 80 -j ACCEPT
   sudo iptables -I INPUT 1 -p tcp --dport 443 -j ACCEPT
   sudo netfilter-persistent save
   ```
3. Test: `nc -zv YOUR_IP 80`

### Build fails with "wrong architecture"
```bash
# Must build for ARM64
GOOS=linux GOARCH=arm64 go build -o minirail ./cmd/minirail

# Verify
file minirail  # Should show: ARM aarch64
```

### Docker image fails
```bash
# Explicitly specify platform
docker pull --platform linux/arm64 IMAGE_NAME
```

## 🎉 Success Stories

> "Running minirail on Oracle Free Tier with 5 apps, 0 cost, been up for 3 months" - Community user

Share your setup! Open an issue or PR.

## 📖 Learn More

- **Oracle Always Free:** https://www.oracle.com/cloud/free/
- **A1 Compute:** https://docs.oracle.com/en-us/iaas/Content/Compute/References/arm.htm
- **Idle Policy:** https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm#compute__idleinstances

---

**Cost:** $0/month | **Platform:** ARM64 | **Provider:** Oracle Cloud Always Free
