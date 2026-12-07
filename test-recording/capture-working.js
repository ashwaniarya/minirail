const { chromium } = require('playwright');
const fs = require('fs');

(async () => {
  const browser = await chromium.launch({
    headless: true,
    args: ['--no-sandbox', '--disable-setuid-sandbox']
  });
  
  const context = await browser.newContext({
    viewport: { width: 1280, height: 720 },
    httpCredentials: { username: 'admin', password: 'admin' }
  });
  
  const page = await context.newPage();
  
  try {
    // Dashboard
    await page.goto('http://localhost:8080', { waitUntil: 'networkidle' });
    await page.waitForTimeout(2000);
    await page.screenshot({ path: '/opt/cursor/artifacts/dashboard-working.png', fullPage: true });
    console.log('✅ Dashboard screenshot saved');
    
    // Check content
    const content = await page.textContent('body');
    console.log('Dashboard text:', content.substring(0, 200));
    
    // App detail if exists
    const appLinks = await page.locator('a:has-text("hello")').count();
    if (appLinks > 0) {
      await page.click('a:has-text("hello")');
      await page.waitForTimeout(2000);
      await page.screenshot({ path: '/opt/cursor/artifacts/app-detail-working.png', fullPage: true });
      console.log('✅ App detail screenshot saved');
    }
    
  } catch (error) {
    console.error('Error:', error.message);
  }
  
  await browser.close();
  
  // Check file sizes
  const files = ['/opt/cursor/artifacts/dashboard-working.png', '/opt/cursor/artifacts/app-detail-working.png'];
  files.forEach(file => {
    if (fs.existsSync(file)) {
      const stats = fs.statSync(file);
      console.log(`${file.split('/').pop()}: ${(stats.size / 1024).toFixed(1)} KB`);
    }
  });
})();
