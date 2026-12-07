const { chromium } = require('playwright');
const fs = require('fs');
const path = require('path');

(async () => {
  console.log('🎬 Starting browser recording...');
  
  const browser = await chromium.launch({
    headless: true,
    args: ['--no-sandbox', '--disable-setuid-sandbox']
  });
  
  const context = await browser.newContext({
    viewport: { width: 1280, height: 720 },
    recordVideo: {
      dir: '/tmp/videos',
      size: { width: 1280, height: 720 }
    }
  });
  
  const page = await context.newPage();
  
  try {
    console.log('📍 1. Navigating to dashboard...');
    await page.goto('http://localhost:8080', { 
      timeout: 10000,
      waitUntil: 'networkidle'
    });
    
    // Basic auth
    await page.authenticate({ username: 'admin', password: 'admin' });
    await page.goto('http://localhost:8080');
    await page.waitForTimeout(2000);
    
    console.log('📸 Screenshot: dashboard');
    await page.screenshot({ path: '/opt/cursor/artifacts/01-dashboard.png', fullPage: true });
    
    console.log('📍 2. Navigating to app detail page...');
    await page.click('text=hello');
    await page.waitForTimeout(2000);
    
    console.log('📸 Screenshot: app detail');
    await page.screenshot({ path: '/opt/cursor/artifacts/02-app-detail.png', fullPage: true });
    
    console.log('📍 3. Opening app in new tab (via published port 32768)...');
    const appPage = await context.newPage();
    await appPage.goto('http://localhost:32768', { waitUntil: 'networkidle' });
    await appPage.waitForTimeout(2000);
    
    console.log('📸 Screenshot: app running');
    await appPage.screenshot({ path: '/opt/cursor/artifacts/03-app-running.png' });
    
    const appContent = await appPage.content();
    console.log('✅ App content preview:', appContent.substring(0, 200));
    
    await appPage.close();
    
    console.log('📍 4. Testing delete...');
    await page.click('button:has-text("Delete")');
    await page.waitForTimeout(2000);
    
    console.log('📸 Screenshot: after delete');
    await page.screenshot({ path: '/opt/cursor/artifacts/04-after-delete.png', fullPage: true });
    
    console.log('✅ Test complete!');
    
  } catch (error) {
    console.error('❌ Error:', error.message);
    await page.screenshot({ path: '/opt/cursor/artifacts/error.png' });
  }
  
  await context.close();
  await browser.close();
  
  // Move video
  console.log('🎥 Saving video...');
  const videoDir = '/tmp/videos';
  const videos = fs.readdirSync(videoDir);
  if (videos.length > 0) {
    const videoPath = path.join(videoDir, videos[0]);
    const destPath = '/opt/cursor/artifacts/minirail-test.webm';
    fs.copyFileSync(videoPath, destPath);
    const stats = fs.statSync(destPath);
    console.log(`✅ Video saved: ${destPath} (${(stats.size / 1024).toFixed(0)} KB)`);
  }
  
  console.log('\n📊 Artifacts created:');
  const artifacts = fs.readdirSync('/opt/cursor/artifacts');
  artifacts.forEach(file => {
    const filePath = path.join('/opt/cursor/artifacts', file);
    const stats = fs.statSync(filePath);
    console.log(`  - ${file}: ${(stats.size / 1024).toFixed(0)} KB`);
  });
})();
